//go:build integration

package tripcommands_test

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/zhelnovape/template/internal/consumer/tripcommands"
	"github.com/zhelnovape/template/internal/infra/clock"
	"github.com/zhelnovape/template/internal/infra/kafka"
	"github.com/zhelnovape/template/internal/infra/postgres"
	"github.com/zhelnovape/template/internal/infra/postgres/transaction"
	commandrepo "github.com/zhelnovape/template/internal/repository/command"
	triprepo "github.com/zhelnovape/template/internal/repository/trip"
	createtripcmd "github.com/zhelnovape/template/internal/usecase/command/createtrip"
	createtripuc "github.com/zhelnovape/template/internal/usecase/trip/create"
)

const (
	queryTimeout = 3 * time.Second
	waitTimeout  = 20 * time.Second
)

type settledHandler struct {
	inner   kafka.Handler
	settled chan struct{}
}

func (h settledHandler) Handle(ctx context.Context, rec kafka.Record) error {
	err := h.inner.Handle(ctx, rec)
	if err == nil {
		h.settled <- struct{}{}
	}
	return err
}

type integrationEnv struct {
	pool     *pgxpool.Pool
	brokers  []string
	settled  chan struct{}
	producer *kafka.Producer
	tp       *sdktrace.TracerProvider
	spans    *tracetest.SpanRecorder
}

func setup(t *testing.T) *integrationEnv {
	t.Helper()

	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("DATABASE_URL")
	}
	require.NotEmpty(t, databaseURL, "set TEST_DATABASE_URL or DATABASE_URL")

	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	mp := sdkmetric.NewMeterProvider()

	queryTracer, err := postgres.NewQueryTracer(tp, mp)
	require.NoError(t, err)
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	poolConfig.ConnConfig.Tracer = queryTracer

	pool, err := pgxpool.NewWithConfig(context.Background(), poolConfig)
	require.NoError(t, err)
	require.NoError(t, pool.Ping(context.Background()))
	t.Cleanup(pool.Close)

	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, topic), kfake.SeedTopics(1, dlqTopic))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	brokers := cluster.ListenAddrs()

	logger := slog.New(slog.DiscardHandler)
	tel := kafka.Telemetry{
		TracerProvider: tp,
		MeterProvider:  mp,
		Propagator:     propagation.TraceContext{},
	}
	meter := tel.MeterProvider.Meter("test")

	producer, err := kafka.NewProducer(kafka.ProducerConfig{Brokers: brokers, PublishTimeout: 5 * time.Second}, tel)
	require.NoError(t, err)
	t.Cleanup(producer.Close)

	txManager := transaction.New(pool, queryTimeout)
	created, err := meter.Int64Counter("tripgo.trips.created")
	require.NoError(t, err)
	createTrip := createtripuc.New(triprepo.New(pool, queryTimeout), txManager, clock.New(), logger, created)
	usecase := createtripcmd.New(createTrip, commandrepo.New(pool, queryTimeout), txManager)

	handler, err := tripcommands.New(usecase, producer, dlqTopic, clock.New(), logger, meter)
	require.NoError(t, err)

	settled := make(chan struct{}, 10)
	consumer, err := kafka.NewConsumer(
		kafka.ConsumerConfig{
			Brokers:        brokers,
			Group:          "trip-service",
			Topic:          topic,
			Concurrency:    3,
			MaxPollRecords: 100,
			RetryDelay:     10 * time.Millisecond,
			CommitTimeout:  5 * time.Second,
			LagInterval:    time.Second,
		},
		settledHandler{inner: handler, settled: settled},
		logger,
		tel,
	)
	require.NoError(t, err)
	require.NoError(t, consumer.Start(context.Background()))
	t.Cleanup(func() { require.NoError(t, consumer.Stop(context.Background())) })

	return &integrationEnv{pool: pool, brokers: brokers, settled: settled, producer: producer, tp: tp, spans: spans}
}

func (e *integrationEnv) send(t *testing.T, driverID uuid.UUID, value string) {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(e.brokers...))
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	require.NoError(t, client.ProduceSync(ctx, &kgo.Record{
		Topic:   topic,
		Key:     []byte(driverID.String()),
		Value:   []byte(value),
		Headers: []kgo.RecordHeader{{Key: "content-type", Value: []byte("application/json")}},
	}).FirstErr())
}

func (e *integrationEnv) awaitSettled(t *testing.T) {
	t.Helper()

	select {
	case <-e.settled:
	case <-time.After(waitTimeout):
		t.Fatal("the consumer did not settle the message in time")
	}
}

func (e *integrationEnv) countTrips(t *testing.T, driverID uuid.UUID) int {
	t.Helper()

	var n int
	require.NoError(t, e.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM trips WHERE driver_id = $1", driverID).Scan(&n))
	return n
}

func (e *integrationEnv) cleanup(t *testing.T, driverIDs ...uuid.UUID) {
	t.Helper()

	t.Cleanup(func() {
		for _, id := range driverIDs {
			_, err := e.pool.Exec(context.Background(), "DELETE FROM trips WHERE driver_id = $1", id)
			require.NoError(t, err)
		}
	})
}

func (e *integrationEnv) consumeDLQ(t *testing.T) *kgo.Record {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(e.brokers...), kgo.ConsumeTopics(dlqTopic))
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	fetches := client.PollRecords(ctx, 1)
	require.NoError(t, fetches.Err())
	require.Len(t, fetches.Records(), 1)
	return fetches.Records()[0]
}

func TestIntegration_CommandCreatesTrip(t *testing.T) {
	e := setup(t)
	driverID, commandID := uuid.New(), uuid.New()
	e.cleanup(t, driverID)

	e.send(t, driverID, validPayload(commandID, driverID))
	e.awaitSettled(t)

	require.Equal(t, 1, e.countTrips(t, driverID))

	var registered int
	require.NoError(t, e.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM processed_commands WHERE command_id = $1", commandID).Scan(&registered))
	assert.Equal(t, 1, registered)

	var status string
	require.NoError(t, e.pool.QueryRow(context.Background(),
		"SELECT status FROM trips WHERE driver_id = $1", driverID).Scan(&status))
	assert.Equal(t, "active", status)
}

func TestIntegration_RedeliveredCommandDoesNotCreateSecondTrip(t *testing.T) {
	e := setup(t)
	driverID, commandID := uuid.New(), uuid.New()
	e.cleanup(t, driverID)
	payload := validPayload(commandID, driverID)

	e.send(t, driverID, payload)
	e.awaitSettled(t)
	e.send(t, driverID, payload)
	e.awaitSettled(t)

	assert.Equal(t, 1, e.countTrips(t, driverID))
}

func TestIntegration_BrokenMessageGoesToDLQAndDoesNotBlockPartition(t *testing.T) {
	e := setup(t)
	driverID, commandID := uuid.New(), uuid.New()
	e.cleanup(t, driverID)

	e.send(t, driverID, "{definitely not json")
	e.send(t, driverID, validPayload(commandID, driverID))
	e.awaitSettled(t)
	e.awaitSettled(t)

	assert.Equal(t, 1, e.countTrips(t, driverID))

	dlq := e.consumeDLQ(t)
	assert.Equal(t, "{definitely not json", string(dlq.Value))
	assert.Equal(t, driverID.String(), string(dlq.Key))

	headers := map[string]string{}
	for _, h := range dlq.Headers {
		headers[h.Key] = string(h.Value)
	}
	for _, key := range []string{
		"dlq.reason", "dlq.error", "dlq.original_topic",
		"dlq.original_partition", "dlq.original_offset", "dlq.occurred_at",
	} {
		assert.NotEmpty(t, headers[key], key)
	}
	assert.Equal(t, "invalid_message", headers["dlq.reason"])
	assert.Equal(t, topic, headers["dlq.original_topic"])
}

func TestIntegration_BusyDriverGoesToDLQ(t *testing.T) {
	e := setup(t)
	driverID := uuid.New()
	e.cleanup(t, driverID)

	e.send(t, driverID, validPayload(uuid.New(), driverID))
	e.awaitSettled(t)
	e.send(t, driverID, validPayload(uuid.New(), driverID))
	e.awaitSettled(t)

	assert.Equal(t, 1, e.countTrips(t, driverID))
	dlq := e.consumeDLQ(t)
	for _, h := range dlq.Headers {
		if h.Key == "dlq.reason" {
			assert.Equal(t, "driver_busy", string(h.Value))
		}
	}
}

func TestIntegration_TraceContinuesFromPublishThroughConsumeToDatabase(t *testing.T) {
	e := setup(t)
	driverID, commandID := uuid.New(), uuid.New()
	e.cleanup(t, driverID)

	ctx, root := e.tp.Tracer("test").Start(context.Background(), "request")
	err := e.producer.Publish(ctx, kafka.Message{
		Topic: topic,
		Key:   []byte(driverID.String()),
		Value: []byte(validPayload(commandID, driverID)),
	})
	root.End()
	require.NoError(t, err)
	e.awaitSettled(t)

	traceID := root.SpanContext().TraceID()
	byName := map[string]sdktrace.ReadOnlySpan{}
	var dbSpans []sdktrace.ReadOnlySpan
	for _, span := range e.spans.Ended() {
		if span.SpanContext().TraceID() != traceID {
			continue
		}
		byName[span.Name()] = span
		for _, kv := range span.Attributes() {
			if string(kv.Key) == "db.collection.name" && kv.Value.AsString() == "trips" {
				dbSpans = append(dbSpans, span)
			}
		}
	}

	publish, consume := byName["publish"], byName["consume"]
	require.NotNil(t, publish, "publish span is missing in the trace")
	require.NotNil(t, consume, "consume span is missing in the trace")
	assert.Equal(t, root.SpanContext().SpanID(), publish.Parent().SpanID())
	assert.Equal(t, publish.SpanContext().SpanID(), consume.Parent().SpanID())

	require.NotEmpty(t, dbSpans, "no database spans in the trace")
	for _, span := range dbSpans {
		assert.Equal(t, consume.SpanContext().SpanID(), span.Parent().SpanID(), span.Name())
	}
}
