package kafka

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	instrumentationName = "github.com/zhelnovape/template/internal/infra/kafka"
	destinationAttr     = "messaging.destination.name"
)

type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	Propagator     propagation.TextMapPropagator
}

type Header struct {
	Key   string
	Value []byte
}

type Message struct {
	Topic   string
	Key     []byte
	Value   []byte
	Headers []Header
}

type ProducerConfig struct {
	Brokers        []string
	PublishTimeout time.Duration
}

type Producer struct {
	client     *kgo.Client
	timeout    time.Duration
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	duration   metric.Float64Histogram
}

func NewProducer(cfg ProducerConfig, tel Telemetry) (*Producer, error) {
	duration, err := tel.MeterProvider.Meter(instrumentationName).Float64Histogram(
		"messaging.publish.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Duration of publishing a message to a topic."),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10),
	)
	if err != nil {
		return nil, fmt.Errorf("create publish duration histogram: %w", err)
	}

	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.RecordDeliveryTimeout(cfg.PublishTimeout),
		kgo.ProduceRequestTimeout(cfg.PublishTimeout),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka producer: %w", err)
	}

	return &Producer{
		client:     client,
		timeout:    cfg.PublishTimeout,
		tracer:     tel.TracerProvider.Tracer(instrumentationName),
		propagator: tel.Propagator,
		duration:   duration,
	}, nil
}

func (p *Producer) Publish(ctx context.Context, msg Message) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	ctx, span := p.tracer.Start(ctx, "publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String(destinationAttr, msg.Topic),
		),
	)
	defer span.End()

	record := &kgo.Record{Topic: msg.Topic, Key: msg.Key, Value: msg.Value}
	for _, h := range msg.Headers {
		record.Headers = append(record.Headers, kgo.RecordHeader{Key: h.Key, Value: h.Value})
	}
	p.propagator.Inject(ctx, NewHeaderCarrier(&record.Headers))

	start := time.Now()
	err := p.produce(ctx, record)
	p.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
		attribute.String(destinationAttr, msg.Topic),
	))

	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish message")
		return fmt.Errorf("publish to %s: %w", msg.Topic, err)
	}
	return nil
}

// produce публикует запись асинхронно и ждёт результат не дольше ctx.
// RecordDeliveryTimeout не гарантирует возврат за заданное время: при
// идемпотентности franz-go может ждать подтверждения уже отправленной записи,
// поэтому ожидание ограничено ctx отдельно. Запись в этом случае может
// всё же дойти до брокера, а callback отработает позже в буферизованный канал.
func (p *Producer) produce(ctx context.Context, record *kgo.Record) error {
	done := make(chan error, 1)
	p.client.Produce(ctx, record, func(_ *kgo.Record, err error) {
		done <- err
	})

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Producer) Close() {
	p.client.Close()
}
