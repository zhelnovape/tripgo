package kafka_test

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/zhelnovape/template/internal/infra/kafka"
)

const (
	commandsTopic = "trip.commands.v1"
	group         = "trip-service"
	waitTimeout   = 15 * time.Second
)

type handlerFunc func(ctx context.Context, rec kafka.Record) error

func (f handlerFunc) Handle(ctx context.Context, rec kafka.Record) error { return f(ctx, rec) }

type consumerEnv struct {
	consumer *kafka.Consumer
	reader   *sdkmetric.ManualReader
	spans    *tracetest.SpanRecorder
	tp       *sdktrace.TracerProvider
}

func newCluster3(t *testing.T) []string {
	t.Helper()

	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, commandsTopic))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	return cluster.ListenAddrs()
}

func newConsumer(t *testing.T, brokers []string, handler kafka.Handler) *consumerEnv {
	t.Helper()

	e := &consumerEnv{
		reader: sdkmetric.NewManualReader(),
		spans:  tracetest.NewSpanRecorder(),
	}
	e.tp = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(e.spans))

	c, err := kafka.NewConsumer(
		kafka.ConsumerConfig{
			Brokers:        brokers,
			Group:          group,
			Topic:          commandsTopic,
			Concurrency:    3,
			MaxPollRecords: 100,
			RetryDelay:     10 * time.Millisecond,
			CommitTimeout:  5 * time.Second,
			LagInterval:    20 * time.Millisecond,
		},
		handler,
		slog.New(slog.DiscardHandler),
		kafka.Telemetry{
			TracerProvider: e.tp,
			MeterProvider:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(e.reader)),
			Propagator:     propagation.TraceContext{},
		},
	)
	require.NoError(t, err)
	e.consumer = c
	return e
}

func (e *consumerEnv) start(t *testing.T) {
	t.Helper()

	require.NoError(t, e.consumer.Start(context.Background()))
	t.Cleanup(func() { _ = e.consumer.Stop(context.Background()) })
}

func produce(t *testing.T, brokers []string, records ...*kgo.Record) {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	require.NoError(t, client.ProduceSync(ctx, records...).FirstErr())
}

func record(partition int32, value string) *kgo.Record {
	return &kgo.Record{Topic: commandsTopic, Partition: partition, Key: []byte("k"), Value: []byte(value)}
}

func committed(t *testing.T, brokers []string) map[int32]int64 {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	offsets, err := kadm.NewClient(client).FetchOffsets(ctx, group)
	require.NoError(t, err)

	out := map[int32]int64{}
	offsets.Each(func(o kadm.OffsetResponse) {
		if o.Topic == commandsTopic {
			out[o.Partition] = o.At
		}
	})
	return out
}

type signalContext struct {
	context.Context

	waiting chan struct{}
	once    sync.Once
}

func newSignalContext() *signalContext {
	return &signalContext{Context: context.Background(), waiting: make(chan struct{})}
}

func (c *signalContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func waitFor[T any](t *testing.T, ch <-chan T) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for the consumer")
		panic("unreachable")
	}
}

func TestConsumer_ProcessesRecordsInPartitionOrder(t *testing.T) {
	brokers := newCluster3(t)
	var (
		mu   sync.Mutex
		seen = map[int32][]string{}
	)
	done := make(chan struct{})
	total := 0

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, rec kafka.Record) error {
		mu.Lock()
		defer mu.Unlock()
		seen[rec.Partition] = append(seen[rec.Partition], string(rec.Value))
		if total++; total == 9 {
			close(done)
		}
		return nil
	}))

	records := make([]*kgo.Record, 0, 9)
	for i := range 3 {
		for p := range int32(3) {
			records = append(records, record(p, strconv.Itoa(i)))
		}
	}
	produce(t, brokers, records...)
	e.start(t)

	waitFor(t, done)

	mu.Lock()
	defer mu.Unlock()
	for p := range int32(3) {
		assert.Equal(t, []string{"0", "1", "2"}, seen[p], "partition %d", p)
	}
}

func TestConsumer_CommitsOffsetsAfterProcessing(t *testing.T) {
	brokers := newCluster3(t)
	processed := make(chan struct{}, 2)

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, _ kafka.Record) error {
		processed <- struct{}{}
		return nil
	}))
	produce(t, brokers, record(0, "a"), record(0, "b"))
	e.start(t)

	waitFor(t, processed)
	waitFor(t, processed)
	require.NoError(t, e.consumer.Stop(context.Background()))

	assert.Equal(t, int64(2), committed(t, brokers)[0])
}

func TestConsumer_DoesNotCommitBeforeHandlerFinishes(t *testing.T) {
	brokers := newCluster3(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, _ kafka.Record) error {
		started <- struct{}{}
		<-release
		return nil
	}))
	produce(t, brokers, record(0, "a"))
	e.start(t)

	waitFor(t, started)
	assert.Empty(t, committed(t, brokers))

	close(release)
	require.NoError(t, e.consumer.Stop(context.Background()))
	assert.Equal(t, int64(1), committed(t, brokers)[0])
}

func TestConsumer_PartitionsAreIndependent(t *testing.T) {
	brokers := newCluster3(t)
	blocked := make(chan struct{})
	release := make(chan struct{})
	other := make(chan string, 1)

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, rec kafka.Record) error {
		if rec.Partition == 0 {
			close(blocked)
			<-release
			return nil
		}
		other <- string(rec.Value)
		return nil
	}))
	produce(t, brokers, record(0, "slow"), record(1, "fast"))
	e.start(t)

	waitFor(t, blocked)
	assert.Equal(t, "fast", waitFor(t, other))

	close(release)
}

func TestConsumer_RetriesUnsettledRecordWithoutSkippingIt(t *testing.T) {
	brokers := newCluster3(t)
	var (
		mu       sync.Mutex
		attempts int
		order    []string
	)
	done := make(chan struct{})

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, rec kafka.Record) error {
		mu.Lock()
		defer mu.Unlock()
		if string(rec.Value) == "first" {
			if attempts++; attempts < 3 {
				return assert.AnError
			}
		}
		order = append(order, string(rec.Value))
		if len(order) == 2 {
			close(done)
		}
		return nil
	}))
	produce(t, brokers, record(0, "first"), record(0, "second"))
	e.start(t)

	waitFor(t, done)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 3, attempts)
	assert.Equal(t, []string{"first", "second"}, order)
}

func TestConsumer_RetryErrorRepeatsOnlyRetryStep(t *testing.T) {
	brokers := newCluster3(t)
	var (
		mu      sync.Mutex
		handles int
		retries int
	)
	done := make(chan struct{})

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, _ kafka.Record) error {
		mu.Lock()
		defer mu.Unlock()
		handles++
		return &kafka.RetryError{
			Err: assert.AnError,
			Retry: func(context.Context) error {
				mu.Lock()
				defer mu.Unlock()
				if retries++; retries < 3 {
					return assert.AnError
				}
				close(done)
				return nil
			},
		}
	}))
	produce(t, brokers, record(0, "a"))
	e.start(t)

	waitFor(t, done)
	require.NoError(t, e.consumer.Stop(context.Background()))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, handles)
	assert.Equal(t, 3, retries)
	assert.Equal(t, int64(1), committed(t, brokers)[0])
}

func TestConsumer_FailingPartitionDoesNotBlockOthers(t *testing.T) {
	brokers := newCluster3(t)
	otherDone := make(chan struct{})

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, rec kafka.Record) error {
		if rec.Partition == 0 {
			select {
			case <-otherDone:
				return nil
			default:
				return assert.AnError
			}
		}
		if string(rec.Value) == "y" {
			close(otherDone)
		}
		return nil
	}))
	produce(t, brokers, record(0, "stuck"), record(1, "x"))
	e.start(t)

	time.Sleep(100 * time.Millisecond)
	produce(t, brokers, record(1, "y"))

	waitFor(t, otherDone)
}

func TestConsumer_StopFinishesCurrentRecordAndSkipsTheRest(t *testing.T) {
	brokers := newCluster3(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var (
		mu   sync.Mutex
		seen []string
	)

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, rec kafka.Record) error {
		mu.Lock()
		seen = append(seen, string(rec.Value))
		mu.Unlock()
		if string(rec.Value) == "a" {
			close(started)
			<-release
		}
		return nil
	}))
	produce(t, brokers, record(0, "a"), record(0, "b"), record(0, "c"))
	e.start(t)
	waitFor(t, started)

	stopCtx := newSignalContext()
	stopped := make(chan error, 1)
	go func() { stopped <- e.consumer.Stop(stopCtx) }()

	waitFor(t, stopCtx.waiting)
	select {
	case err := <-stopped:
		t.Fatalf("stop returned while a record was being processed: %v", err)
	default:
	}
	close(release)

	require.NoError(t, waitFor(t, stopped))
	mu.Lock()
	assert.Equal(t, []string{"a"}, seen)
	mu.Unlock()
	assert.Equal(t, int64(1), committed(t, brokers)[0])
}

func TestConsumer_StopForcesCancellationWhenContextExpires(t *testing.T) {
	brokers := newCluster3(t)
	started := make(chan struct{})

	e := newConsumer(t, brokers, handlerFunc(func(ctx context.Context, _ kafka.Record) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}))
	produce(t, brokers, record(0, "a"))
	e.start(t)
	waitFor(t, started)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.ErrorIs(t, e.consumer.Stop(ctx), context.Canceled)
	assert.Empty(t, committed(t, brokers))
}

func TestConsumer_StartTwiceAndStopTwice(t *testing.T) {
	brokers := newCluster3(t)
	e := newConsumer(t, brokers, handlerFunc(func(context.Context, kafka.Record) error { return nil }))

	require.NoError(t, e.consumer.Start(context.Background()))
	require.ErrorIs(t, e.consumer.Start(context.Background()), kafka.ErrAlreadyStarted)

	require.NoError(t, e.consumer.Stop(context.Background()))
	require.NoError(t, e.consumer.Stop(context.Background()))
	require.ErrorIs(t, e.consumer.Start(context.Background()), kafka.ErrStopped)
}

func TestConsumer_StopWithoutStart(t *testing.T) {
	brokers := newCluster3(t)
	e := newConsumer(t, brokers, handlerFunc(func(context.Context, kafka.Record) error { return nil }))

	require.NoError(t, e.consumer.Stop(context.Background()))
}

func TestConsumer_ContinuesTraceFromRecordHeaders(t *testing.T) {
	brokers := newCluster3(t)
	handled := make(chan context.Context, 1)

	e := newConsumer(t, brokers, handlerFunc(func(ctx context.Context, _ kafka.Record) error {
		handled <- ctx
		return nil
	}))

	producer, producerEnv := newProducer(t, brokers, 5*time.Second)
	ctx, parent := producerEnv.tp.Tracer("test").Start(context.Background(), "request")
	require.NoError(t, producer.Publish(ctx, kafka.Message{Topic: commandsTopic, Key: []byte("k"), Value: []byte("v")}))
	parent.End()
	e.start(t)

	waitFor(t, handled)
	require.NoError(t, e.consumer.Stop(context.Background()))

	var consume sdktrace.ReadOnlySpan
	for _, s := range e.spans.Ended() {
		if s.Name() == "consume" {
			consume = s
		}
	}
	require.NotNil(t, consume)
	assert.Equal(t, parent.SpanContext().TraceID(), consume.SpanContext().TraceID())
	assert.True(t, consume.Parent().IsValid())

	var destination string
	for _, kv := range consume.Attributes() {
		if string(kv.Key) == "messaging.destination.name" {
			destination = kv.Value.AsString()
		}
	}
	assert.Equal(t, commandsTopic, destination)
}

func TestConsumer_ReportsLag(t *testing.T) {
	brokers := newCluster3(t)
	started := make(chan struct{})
	release := make(chan struct{})

	e := newConsumer(t, brokers, handlerFunc(func(_ context.Context, _ kafka.Record) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return nil
	}))
	produce(t, brokers, record(0, "a"), record(0, "b"), record(0, "c"))
	e.start(t)
	waitFor(t, started)

	require.Eventually(t, func() bool { return e.lag(t) == 3 }, waitTimeout, 20*time.Millisecond)

	close(release)
	require.Eventually(t, func() bool { return e.lag(t) == 0 }, waitTimeout, 20*time.Millisecond)
}

func (e *consumerEnv) lag(t *testing.T) int64 {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, e.reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "tripgo.consumer.lag" {
				continue
			}
			gauge, ok := m.Data.(metricdata.Gauge[int64])
			require.True(t, ok)
			require.Len(t, gauge.DataPoints, 1)
			return gauge.DataPoints[0].Value
		}
	}
	return -1
}
