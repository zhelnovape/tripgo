package kafka_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/goleak"

	"github.com/zhelnovape/template/internal/infra/kafka"
)

const topic = "trip.events.v1"

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

type env struct {
	spans  *tracetest.SpanRecorder
	tp     *sdktrace.TracerProvider
	reader *sdkmetric.ManualReader
}

func newProducer(t *testing.T, brokers []string, timeout time.Duration) (*kafka.Producer, *env) {
	t.Helper()

	e := &env{
		spans:  tracetest.NewSpanRecorder(),
		reader: sdkmetric.NewManualReader(),
	}
	e.tp = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(e.spans))

	p, err := kafka.NewProducer(
		kafka.ProducerConfig{Brokers: brokers, PublishTimeout: timeout},
		kafka.Telemetry{
			TracerProvider: e.tp,
			MeterProvider:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(e.reader)),
			Propagator:     propagation.TraceContext{},
		},
	)
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return p, e
}

func newCluster(t *testing.T) *kfake.Cluster {
	t.Helper()

	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, topic))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	return cluster
}

func consumeOne(t *testing.T, brokers []string) *kgo.Record {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic))
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	fetches := client.PollRecords(ctx, 1)
	require.NoError(t, fetches.Err())
	records := fetches.Records()
	require.Len(t, records, 1)
	return records[0]
}

func header(r *kgo.Record, key string) string {
	for _, h := range r.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

func TestProducer_Publish(t *testing.T) {
	cluster := newCluster(t)
	p, e := newProducer(t, cluster.ListenAddrs(), 5*time.Second)

	ctx, parent := e.tp.Tracer("test").Start(context.Background(), "request")
	err := p.Publish(ctx, kafka.Message{
		Topic:   topic,
		Key:     []byte("trip-1"),
		Value:   []byte(`{"a":1}`),
		Headers: []kafka.Header{{Key: "event_type", Value: []byte("trip.completed")}},
	})
	parent.End()
	require.NoError(t, err)

	got := consumeOne(t, cluster.ListenAddrs())
	assert.Equal(t, "trip-1", string(got.Key))
	assert.JSONEq(t, `{"a":1}`, string(got.Value))
	assert.Equal(t, "trip.completed", header(got, "event_type"))

	traceparent := header(got, "traceparent")
	assert.Contains(t, traceparent, parent.SpanContext().TraceID().String())

	var publish sdktrace.ReadOnlySpan
	for _, s := range e.spans.Ended() {
		if s.Name() == "publish" {
			publish = s
		}
	}
	require.NotNil(t, publish)
	assert.Equal(t, trace.SpanKindProducer, publish.SpanKind())
	assert.Equal(t, parent.SpanContext().SpanID(), publish.Parent().SpanID())
	assert.Contains(t, traceparent, publish.SpanContext().SpanID().String())

	var destination string
	for _, kv := range publish.Attributes() {
		if string(kv.Key) == "messaging.destination.name" {
			destination = kv.Value.AsString()
		}
	}
	assert.Equal(t, topic, destination)
}

func TestProducer_RecordsDurationMetric(t *testing.T) {
	cluster := newCluster(t)
	p, e := newProducer(t, cluster.ListenAddrs(), 5*time.Second)

	require.NoError(t, p.Publish(context.Background(), kafka.Message{Topic: topic, Key: []byte("k"), Value: []byte("v")}))

	var rm metricdata.ResourceMetrics
	require.NoError(t, e.reader.Collect(context.Background(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	m := rm.ScopeMetrics[0].Metrics[0]
	assert.Equal(t, "messaging.publish.duration", m.Name)

	hist, ok := m.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, hist.DataPoints, 1)
	destination, _ := hist.DataPoints[0].Attributes.Value("messaging.destination.name")
	assert.Equal(t, topic, destination.AsString())
	assert.Equal(t, uint64(1), hist.DataPoints[0].Count)
}

func TestProducer_BrokerDown(t *testing.T) {
	cluster := newCluster(t)
	brokers := cluster.ListenAddrs()
	cluster.Close()
	p, e := newProducer(t, brokers, time.Second)

	err := p.Publish(context.Background(), kafka.Message{Topic: topic, Key: []byte("k"), Value: []byte("v")})

	require.Error(t, err)

	var failed sdktrace.ReadOnlySpan
	for _, s := range e.spans.Ended() {
		if s.Name() == "publish" {
			failed = s
		}
	}
	require.NotNil(t, failed)
	assert.Equal(t, "Error", failed.Status().Code.String())
}

func TestProducer_PublishReturnsWhenContextIsDone(t *testing.T) {
	cluster := newCluster(t)
	brokers := cluster.ListenAddrs()
	cluster.Close()
	p, _ := newProducer(t, brokers, time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := p.Publish(ctx, kafka.Message{Topic: topic, Key: []byte("k"), Value: []byte("v")})

	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestHeaderCarrier(t *testing.T) {
	t.Parallel()

	headers := []kgo.RecordHeader{{Key: "a", Value: []byte("1")}}
	c := kafka.NewHeaderCarrier(&headers)

	assert.Equal(t, "1", c.Get("a"))
	assert.Empty(t, c.Get("missing"))

	c.Set("a", "2")
	c.Set("b", "3")

	assert.Equal(t, "2", c.Get("a"))
	assert.Equal(t, "3", c.Get("b"))
	assert.ElementsMatch(t, []string{"a", "b"}, c.Keys())
	assert.Len(t, headers, 2)
}
