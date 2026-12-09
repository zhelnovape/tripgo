package container

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"

	"github.com/zhelnovape/template/internal/config"
	"github.com/zhelnovape/template/internal/consumer/tripcommands"
	pushgateway "github.com/zhelnovape/template/internal/gateway/push"
	"github.com/zhelnovape/template/internal/gateway/tripevents"
	"github.com/zhelnovape/template/internal/grpc/interceptor"
	grpcserver "github.com/zhelnovape/template/internal/grpc/server"
	"github.com/zhelnovape/template/internal/grpc/service"
	addpositiongrpc "github.com/zhelnovape/template/internal/grpc/trip/addposition"
	creategrpc "github.com/zhelnovape/template/internal/grpc/trip/create"
	finishgrpc "github.com/zhelnovape/template/internal/grpc/trip/finish"
	getgrpc "github.com/zhelnovape/template/internal/grpc/trip/get"
	listpositionsgrpc "github.com/zhelnovape/template/internal/grpc/trip/listpositions"
	watchgrpc "github.com/zhelnovape/template/internal/grpc/trip/watch"
	"github.com/zhelnovape/template/internal/http/health"
	"github.com/zhelnovape/template/internal/http/middleware"
	positionlisthttp "github.com/zhelnovape/template/internal/http/position/list"
	positionsavehttp "github.com/zhelnovape/template/internal/http/position/save"
	"github.com/zhelnovape/template/internal/http/ready"
	createhttp "github.com/zhelnovape/template/internal/http/trip/create"
	finishhttp "github.com/zhelnovape/template/internal/http/trip/finish"
	gethttp "github.com/zhelnovape/template/internal/http/trip/get"
	"github.com/zhelnovape/template/internal/infra/clock"
	"github.com/zhelnovape/template/internal/infra/hub"
	"github.com/zhelnovape/template/internal/infra/kafka"
	"github.com/zhelnovape/template/internal/infra/postgres"
	"github.com/zhelnovape/template/internal/infra/postgres/transaction"
	"github.com/zhelnovape/template/internal/infra/telemetry"
	commandrepo "github.com/zhelnovape/template/internal/repository/command"
	positionrepo "github.com/zhelnovape/template/internal/repository/position"
	triprepo "github.com/zhelnovape/template/internal/repository/trip"
	createtripcmduc "github.com/zhelnovape/template/internal/usecase/command/createtrip"
	positionlistuc "github.com/zhelnovape/template/internal/usecase/position/list"
	positionsaveuc "github.com/zhelnovape/template/internal/usecase/position/save"
	createuc "github.com/zhelnovape/template/internal/usecase/trip/create"
	finishuc "github.com/zhelnovape/template/internal/usecase/trip/finish"
	getuc "github.com/zhelnovape/template/internal/usecase/trip/get"
	positionsworker "github.com/zhelnovape/template/internal/worker/positions"
)

const (
	serviceName = "trip-service"
	meterName   = "github.com/zhelnovape/template"

	maxPollRecords     = 100
	consumerRetryDelay = time.Second
	lagInterval        = 5 * time.Second
)

type Container struct {
	Server          *http.Server
	GRPCServer      *grpcserver.Server
	Consumer        *kafka.Consumer
	Hub             *hub.Hub
	Logger          *slog.Logger
	PositionsPoller *positionsworker.Poller
	positionQueue   *positionsworker.Queue
	pushClient      *pushgateway.Client
	eventsProducer  *kafka.Producer
	pool            *pgxpool.Pool
	telemetry       *telemetry.Telemetry
}

func New(ctx context.Context, cfg *config.Config) (*Container, error) {
	logger, err := telemetry.NewLogger(os.Stdout, cfg.LogLevel, serviceName)
	if err != nil {
		return nil, fmt.Errorf("create logger: %w", err)
	}

	tel, err := telemetry.New(ctx, cfg.Telemetry, serviceName, logger)
	if err != nil {
		return nil, fmt.Errorf("init telemetry: %w", err)
	}
	meter := tel.MeterProvider.Meter(meterName)

	queryTracer, err := postgres.NewQueryTracer(tel.TracerProvider, tel.MeterProvider)
	if err != nil {
		return nil, errors.Join(err, tel.Shutdown(ctx))
	}

	pool, err := postgres.New(ctx, cfg.DB, queryTracer)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("database initialization failed: %w", err), tel.Shutdown(ctx))
	}
	logger.Info("database connected")

	c := &Container{
		Logger:        logger,
		pool:          pool,
		telemetry:     tel,
		positionQueue: positionsworker.NewQueue(cfg.Positions.QueueSize),
		Hub:           hub.New(cfg.GRPC.WatchBuffer),
	}

	if err := newPositionsPoller(cfg, c, meter); err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}

	eventsPublisher, err := newEventsPublisher(cfg, c, meter)
	if err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}

	uc, err := newUseCases(cfg, c, meter, eventsPublisher)
	if err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}

	handler, err := newHandler(cfg, c, meter, uc)
	if err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}

	c.GRPCServer, err = newGRPCServer(c, meter, uc)
	if err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}

	c.Consumer, err = newConsumer(cfg, c, meter, uc)
	if err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}

	c.Server = &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           handler,
		ReadTimeout:       cfg.HTTP.ReadTimeout,
		ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout,
		WriteTimeout:      cfg.HTTP.WriteTimeout,
		IdleTimeout:       cfg.HTTP.IdleTimeout,
	}

	return c, nil
}

type useCases struct {
	createTripCmd *createtripcmduc.UseCase
	createTrip    *createuc.UseCase
	getTrip       *getuc.UseCase
	finishTrip    *finishuc.UseCase
	savePosition  *positionsaveuc.UseCase
	listPositions *positionlistuc.UseCase
}

func newEventsPublisher(cfg *config.Config, c *Container, meter metric.Meter) (*tripevents.Publisher, error) {
	producer, err := kafka.NewProducer(
		kafka.ProducerConfig{Brokers: cfg.Broker.Brokers, PublishTimeout: cfg.Broker.PublishTimeout},
		kafka.Telemetry{
			TracerProvider: c.telemetry.TracerProvider,
			MeterProvider:  c.telemetry.MeterProvider,
			Propagator:     c.telemetry.Propagator,
		},
	)
	if err != nil {
		return nil, err
	}
	c.eventsProducer = producer

	publisher, err := tripevents.New(producer, cfg.Broker.EventsTopic, clock.New(), meter)
	if err != nil {
		return nil, err
	}
	return publisher, nil
}

func newConsumer(cfg *config.Config, c *Container, meter metric.Meter, uc *useCases) (*kafka.Consumer, error) {
	handler, err := tripcommands.New(
		uc.createTripCmd,
		c.eventsProducer,
		cfg.Broker.DLQTopic,
		clock.New(),
		c.Logger,
		meter,
	)
	if err != nil {
		return nil, err
	}

	return kafka.NewConsumer(
		kafka.ConsumerConfig{
			Brokers:        cfg.Broker.Brokers,
			Group:          cfg.Broker.ConsumerGroup,
			Topic:          cfg.Broker.CommandsTopic,
			Concurrency:    cfg.Broker.Concurrency,
			MaxPollRecords: maxPollRecords,
			RetryDelay:     consumerRetryDelay,
			CommitTimeout:  cfg.DB.QueryTimeout,
			LagInterval:    lagInterval,
		},
		handler,
		c.Logger,
		kafka.Telemetry{
			TracerProvider: c.telemetry.TracerProvider,
			MeterProvider:  c.telemetry.MeterProvider,
			Propagator:     c.telemetry.Propagator,
		},
	)
}

func newUseCases(cfg *config.Config, c *Container, meter metric.Meter, events *tripevents.Publisher) (*useCases, error) {
	tripsCreated, err := meter.Int64Counter("tripgo.trips.created",
		metric.WithUnit("{trip}"),
		metric.WithDescription("Number of created trips."),
	)
	if err != nil {
		return nil, fmt.Errorf("create trips created counter: %w", err)
	}

	tripsCompleted, err := meter.Int64Counter("tripgo.trips.completed",
		metric.WithUnit("{trip}"),
		metric.WithDescription("Number of completed trips."),
	)
	if err != nil {
		return nil, fmt.Errorf("create trips completed counter: %w", err)
	}

	positionsSaved, err := meter.Int64Counter("tripgo.positions.saved",
		metric.WithUnit("{position}"),
		metric.WithDescription("Number of saved trip positions."),
	)
	if err != nil {
		return nil, fmt.Errorf("create positions saved counter: %w", err)
	}

	txManager := transaction.New(c.pool, cfg.DB.QueryTimeout)
	tripRepo := triprepo.New(c.pool, cfg.DB.QueryTimeout)
	positionRepo := positionrepo.New(c.pool, cfg.DB.QueryTimeout)
	clk := clock.New()

	createTrip := createuc.New(tripRepo, txManager, clk, c.Logger, tripsCreated)

	return &useCases{
		createTripCmd: createtripcmduc.New(createTrip, commandrepo.New(c.pool, cfg.DB.QueryTimeout), txManager),
		createTrip:    createTrip,
		getTrip:       getuc.New(tripRepo),
		finishTrip:    finishuc.New(tripRepo, txManager, clk, c.Logger, tripsCompleted, events, c.Hub),
		savePosition:  positionsaveuc.New(tripRepo, positionRepo, c.positionQueue, c.Hub, txManager, clk, positionsSaved),
		listPositions: positionlistuc.New(tripRepo, positionRepo),
	}, nil
}

func newGRPCServer(c *Container, meter metric.Meter, uc *useCases) (*grpcserver.Server, error) {
	metrics, err := interceptor.Metrics(meter)
	if err != nil {
		return nil, err
	}
	streamMetrics, err := interceptor.StreamMetrics(meter)
	if err != nil {
		return nil, err
	}

	svc := service.New(
		creategrpc.New(uc.createTrip, c.Logger),
		getgrpc.New(uc.getTrip, c.Logger),
		finishgrpc.New(uc.finishTrip, c.Logger),
		addpositiongrpc.New(uc.savePosition, c.Logger),
		listpositionsgrpc.New(uc.listPositions, c.Logger),
		watchgrpc.New(uc.getTrip, c.Hub, c.Logger),
	)

	return grpcserver.New(svc, c.Logger, grpcserver.Interceptors{
		Unary: []grpc.UnaryServerInterceptor{
			interceptor.Tracing(c.telemetry.TracerProvider, c.telemetry.Propagator),
			metrics,
			interceptor.Logging(c.Logger),
			interceptor.Recover(c.Logger),
		},
		Stream: []grpc.StreamServerInterceptor{
			interceptor.StreamTracing(c.telemetry.TracerProvider, c.telemetry.Propagator),
			streamMetrics,
			interceptor.StreamLogging(c.Logger),
			interceptor.StreamRecover(c.Logger),
		},
	}), nil
}

func newHandler(cfg *config.Config, c *Container, meter metric.Meter, uc *useCases) (http.Handler, error) {
	router := chi.NewRouter()
	router.Method(http.MethodGet, "/health", health.New())
	router.Method(http.MethodGet, "/ready", ready.New(c.pool, cfg.DB.QueryTimeout))
	router.Route("/api/v1/trips", func(r chi.Router) {
		r.Method(http.MethodPost, "/", createhttp.New(uc.createTrip, c.Logger))
		r.Method(http.MethodGet, "/{tripId}", gethttp.New(uc.getTrip, c.Logger))
		r.Method(http.MethodPost, "/{tripId}/finish", finishhttp.New(uc.finishTrip, c.Logger))
		r.Method(http.MethodPost, "/{tripId}/positions", positionsavehttp.New(uc.savePosition, c.Logger))
		r.Method(http.MethodGet, "/{tripId}/positions", positionlisthttp.New(uc.listPositions, c.Logger))
	})

	metrics, err := middleware.Metrics(meter, router)
	if err != nil {
		return nil, err
	}

	return middleware.Chain(router,
		middleware.Recover(c.Logger),
		middleware.Tracing(c.telemetry.TracerProvider, c.telemetry.Propagator, router),
		middleware.Logging(c.Logger, router),
		metrics,
	), nil
}

func newPositionsPoller(cfg *config.Config, c *Container, meter metric.Meter) error {
	pushClient, err := pushgateway.New(
		pushgateway.Config{Addr: cfg.Push.GRPCAddr, RequestTimeout: cfg.Push.RequestTimeout},
		pushgateway.Telemetry{
			TracerProvider: c.telemetry.TracerProvider,
			MeterProvider:  c.telemetry.MeterProvider,
			Propagator:     c.telemetry.Propagator,
		},
	)
	if err != nil {
		return fmt.Errorf("create push client: %w", err)
	}
	c.pushClient = pushClient

	c.PositionsPoller, err = positionsworker.New(
		positionsworker.Config{
			CheckInterval:  cfg.Positions.CheckInterval,
			StaleAfter:     cfg.Positions.StaleAfter,
			Workers:        cfg.Positions.Workers,
			RequestTimeout: cfg.Push.RequestTimeout,
		},
		c.positionQueue,
		triprepo.New(c.pool, cfg.DB.QueryTimeout),
		pushClient,
		c.Logger,
		c.telemetry.TracerProvider,
		meter,
	)
	if err != nil {
		return fmt.Errorf("create positions poller: %w", err)
	}
	return nil
}

func (c *Container) Close(ctx context.Context) error {
	var errs []error
	if c.Consumer != nil {
		if err := c.Consumer.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if c.eventsProducer != nil {
		c.eventsProducer.Close()
	}
	if c.pushClient != nil {
		if err := c.pushClient.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := closePool(ctx, c.pool); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if err := c.telemetry.Shutdown(ctx); err != nil {
		c.Logger.Warn("telemetry shutdown failed", "error", err)
	}
	return errors.Join(errs...)
}

func closePool(ctx context.Context, pool *pgxpool.Pool) error {
	closed := make(chan struct{})
	go func() {
		pool.Close()
		close(closed)
	}()

	select {
	case <-closed:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("close database pool: %w", ctx.Err())
	}
}
