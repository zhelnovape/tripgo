package push

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pushv1 "github.com/zhelnovape/template/internal/generated/push/v1"
	"github.com/zhelnovape/template/internal/grpc/interceptor"
)

const meterName = "github.com/zhelnovape/template/internal/gateway/push"

type Config struct {
	Addr           string
	RequestTimeout time.Duration
}

type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
	Propagator     propagation.TextMapPropagator
}

type Client struct {
	conn    *grpc.ClientConn
	api     pushv1.PushServiceClient
	timeout time.Duration
}

func New(cfg Config, tel Telemetry) (*Client, error) {
	metrics, err := interceptor.ClientMetrics(tel.MeterProvider.Meter(meterName))
	if err != nil {
		return nil, err
	}

	conn, err := grpc.NewClient(cfg.Addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(
			interceptor.ClientTracing(tel.TracerProvider, tel.Propagator),
			metrics,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create push service connection: %w", err)
	}

	return &Client{conn: conn, api: pushv1.NewPushServiceClient(conn), timeout: cfg.RequestTimeout}, nil
}

func (c *Client) RequestPosition(ctx context.Context, tripID, driverID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	_, err := c.api.SendPush(ctx, &pushv1.SendPushRequest{
		RequestId:   uuid.NewString(),
		RecipientId: driverID.String(),
		Kind:        pushv1.PushKind_PUSH_KIND_REQUEST_POSITION,
		Data:        map[string]string{"trip_id": tripID.String()},
	})
	if err != nil {
		return &CallError{Code: status.Code(err), Err: err}
	}
	return nil
}

func (c *Client) Close() error {
	if err := c.conn.Close(); err != nil {
		return fmt.Errorf("close push service connection: %w", err)
	}
	return nil
}
