package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var (
	ErrAlreadyStarted = errors.New("kafka consumer already started")
	ErrStopped        = errors.New("kafka consumer already stopped")
)

type Record struct {
	Topic     string
	Partition int32
	Offset    int64
	Key       []byte
	Value     []byte
	Headers   []Header
	Timestamp time.Time
}

type Handler interface {
	Handle(ctx context.Context, rec Record) error
}

// RetryError сообщает, что результат обработки записи уже определён, но
// завершающий шаг (например, отправка в DLQ) не удался. При повторе consumer
// вызывает Retry вместо повторной обработки записи с начала, поэтому бизнес-логика
// не выполняется второй раз.
type RetryError struct {
	Err   error
	Retry func(ctx context.Context) error
}

func (e *RetryError) Error() string { return e.Err.Error() }

func (e *RetryError) Unwrap() error { return e.Err }

type partitionKey struct {
	topic     string
	partition int32
}

type pendingRetry struct {
	offset int64
	retry  func(ctx context.Context) error
}

type ConsumerConfig struct {
	Brokers        []string
	Group          string
	Topic          string
	Concurrency    int
	MaxPollRecords int
	RetryDelay     time.Duration
	CommitTimeout  time.Duration
	LagInterval    time.Duration
}

const fetchMaxWait = time.Second

type consumerState int

const (
	stateNew consumerState = iota
	stateRunning
	stateStopped
)

type Consumer struct {
	cfg        ConsumerConfig
	client     *kgo.Client
	admin      *kadm.Client
	handler    Handler
	logger     *slog.Logger
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	lag        atomic.Int64
	lagGauge   metric.Registration

	pendingMu sync.Mutex
	pending   map[partitionKey]pendingRetry

	mu         sync.Mutex
	state      consumerState
	baseCtx    context.Context
	cancelPoll context.CancelFunc
	cancelProc context.CancelFunc
	pollCtx    context.Context
	procCtx    context.Context
	done       chan struct{}
	lagDone    chan struct{}
}

func NewConsumer(cfg ConsumerConfig, handler Handler, logger *slog.Logger, tel Telemetry) (*Consumer, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.ConsumerGroup(cfg.Group),
		kgo.ConsumeTopics(cfg.Topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		// Возобновлённая партиция начинает читаться только после завершения
		// текущего long-poll, поэтому ограничиваем его, иначе повтор задержится на 5 с.
		kgo.FetchMaxWait(fetchMaxWait),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka consumer: %w", err)
	}

	c := &Consumer{
		cfg:        cfg,
		client:     client,
		admin:      kadm.NewClient(client),
		handler:    handler,
		logger:     logger,
		tracer:     tel.TracerProvider.Tracer(instrumentationName),
		propagator: tel.Propagator,
		pending:    make(map[partitionKey]pendingRetry),
		done:       make(chan struct{}),
		lagDone:    make(chan struct{}),
	}

	meter := tel.MeterProvider.Meter(instrumentationName)
	lagGauge, err := meter.Int64ObservableGauge("tripgo.consumer.lag",
		metric.WithUnit("{message}"),
		metric.WithDescription("Messages in the topic that the consumer group has not processed yet."),
	)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("create consumer lag gauge: %w", err)
	}
	c.lagGauge, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(lagGauge, c.lag.Load())
		return nil
	}, lagGauge)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("register consumer lag callback: %w", err)
	}

	return c, nil
}

func (c *Consumer) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch c.state {
	case stateRunning:
		return ErrAlreadyStarted
	case stateStopped:
		return ErrStopped
	}
	c.state = stateRunning

	c.baseCtx = ctx
	c.pollCtx, c.cancelPoll = context.WithCancel(ctx)
	c.procCtx, c.cancelProc = context.WithCancel(ctx)

	go c.run()
	go c.runLag()

	c.logger.InfoContext(ctx, "kafka consumer started",
		"topic", c.cfg.Topic,
		"group", c.cfg.Group,
		"concurrency", c.cfg.Concurrency,
	)
	return nil
}

func (c *Consumer) Stop(ctx context.Context) error {
	c.mu.Lock()
	wasRunning := c.state == stateRunning
	if c.state == stateStopped {
		c.mu.Unlock()
		return nil
	}
	c.state = stateStopped
	c.mu.Unlock()

	var err error
	if wasRunning {
		c.cancelPoll()

		select {
		case <-c.done:
			c.logger.InfoContext(ctx, "kafka consumer stopped gracefully")
		case <-ctx.Done():
			c.cancelProc()
			<-c.done
			err = fmt.Errorf("stop kafka consumer: %w", ctx.Err())
			c.logger.WarnContext(ctx, "kafka consumer stopped before finishing the current message")
		}
		<-c.lagDone
		c.cancelProc()
	}

	c.client.Close()
	return errors.Join(err, c.lagGauge.Unregister())
}

func (c *Consumer) stopping() bool {
	return c.pollCtx.Err() != nil
}

func (c *Consumer) run() {
	defer close(c.done)

	for {
		fetches := c.client.PollRecords(c.pollCtx, c.cfg.MaxPollRecords)
		if fetches.IsClientClosed() || c.stopping() {
			c.client.AllowRebalance()
			return
		}

		for _, fe := range fetches.Errors() {
			c.logger.WarnContext(c.baseCtx, "kafka fetch failed",
				"topic", fe.Topic,
				"partition", fe.Partition,
				"error", fe.Err,
			)
		}

		if fetches.NumRecords() == 0 {
			c.client.AllowRebalance()
			if !c.sleep(c.pollCtx, c.cfg.RetryDelay) {
				return
			}
			continue
		}

		c.process(fetches)
		c.client.AllowRebalance()
	}
}

func (c *Consumer) process(fetches kgo.Fetches) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, c.cfg.Concurrency)

	fetches.EachPartition(func(p kgo.FetchTopicPartition) {
		if len(p.Records) == 0 {
			return
		}

		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			c.processPartition(p.Records)
		}()
	})

	wg.Wait()
}

func (c *Consumer) processPartition(records []*kgo.Record) {
	var last *kgo.Record
	defer func() {
		if last != nil {
			c.commit(last)
		}
	}()

	for _, rec := range records {
		if c.stopping() {
			return
		}
		if !c.handle(rec) {
			return
		}
		last = rec
	}
}

func (c *Consumer) handle(rec *kgo.Record) bool {
	ctx := c.propagator.Extract(c.procCtx, NewHeaderCarrier(&rec.Headers))
	ctx, span := c.tracer.Start(ctx, "consume",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String(destinationAttr, rec.Topic),
			attribute.String("messaging.consumer.group.name", c.cfg.Group),
			attribute.Int64("messaging.destination.partition.id", int64(rec.Partition)),
			attribute.Int64("messaging.kafka.offset", rec.Offset),
		),
	)
	defer span.End()

	in := Record{
		Topic:     rec.Topic,
		Partition: rec.Partition,
		Offset:    rec.Offset,
		Key:       rec.Key,
		Value:     rec.Value,
		Timestamp: rec.Timestamp,
	}
	for _, h := range rec.Headers {
		in.Headers = append(in.Headers, Header{Key: h.Key, Value: h.Value})
	}

	var err error
	retry := c.takePending(rec)
	if retry != nil {
		err = retry(ctx)
	} else {
		err = c.handler.Handle(ctx, in)
	}
	if err == nil {
		return true
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, "handle record")
	if c.procCtx.Err() != nil {
		return false
	}

	c.logger.ErrorContext(ctx, "kafka record was not settled, retrying",
		"topic", rec.Topic,
		"partition", rec.Partition,
		"offset", rec.Offset,
		"error", err,
	)

	// Завершающий шаг, который не удался, повторяем снова, а не всю обработку.
	var retryErr *RetryError
	switch {
	case errors.As(err, &retryErr):
		c.setPending(rec, retryErr.Retry)
	case retry != nil:
		c.setPending(rec, retry)
	}
	c.pausePartition(rec)
	return false
}

func (c *Consumer) takePending(rec *kgo.Record) func(ctx context.Context) error {
	key := partitionKey{topic: rec.Topic, partition: rec.Partition}

	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()

	p, ok := c.pending[key]
	delete(c.pending, key)
	if !ok || p.offset != rec.Offset {
		return nil
	}
	return p.retry
}

func (c *Consumer) setPending(rec *kgo.Record, retry func(ctx context.Context) error) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()

	c.pending[partitionKey{topic: rec.Topic, partition: rec.Partition}] = pendingRetry{
		offset: rec.Offset,
		retry:  retry,
	}
}

// pausePartition останавливает чтение только проблемной партиции, возвращает
// её позицию на необработанную запись и возобновляет чтение через RetryDelay.
// Остальные партиции продолжают работать.
func (c *Consumer) pausePartition(rec *kgo.Record) {
	topics := map[string][]int32{rec.Topic: {rec.Partition}}

	c.client.PauseFetchPartitions(topics)
	c.client.SetOffsets(map[string]map[int32]kgo.EpochOffset{
		rec.Topic: {rec.Partition: {Epoch: rec.LeaderEpoch, Offset: rec.Offset}},
	})
	time.AfterFunc(c.cfg.RetryDelay, func() {
		c.client.ResumeFetchPartitions(topics)
	})
}

func (c *Consumer) commit(rec *kgo.Record) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.baseCtx), c.cfg.CommitTimeout)
	defer cancel()

	if err := c.client.CommitRecords(ctx, rec); err != nil {
		c.logger.ErrorContext(ctx, "commit kafka offset failed",
			"topic", rec.Topic,
			"partition", rec.Partition,
			"offset", rec.Offset,
			"error", err,
		)
	}
}

func (c *Consumer) runLag() {
	defer close(c.lagDone)

	c.refreshLag()

	ticker := time.NewTicker(c.cfg.LagInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.pollCtx.Done():
			return
		case <-ticker.C:
			c.refreshLag()
		}
	}
}

func (c *Consumer) refreshLag() {
	ctx, cancel := context.WithTimeout(c.pollCtx, c.cfg.CommitTimeout)
	defer cancel()

	lags, err := c.admin.Lag(ctx, c.cfg.Group)
	if err != nil {
		c.logger.DebugContext(ctx, "fetch consumer lag failed", "error", err)
		return
	}

	group, ok := lags[c.cfg.Group]
	if !ok || group.Error() != nil {
		return
	}
	c.lag.Store(group.Lag.TotalByTopic()[c.cfg.Topic].Lag)
}

func (c *Consumer) sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
