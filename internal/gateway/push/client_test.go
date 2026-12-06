package push_test

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/zhelnovape/template/internal/gateway/push"
	pushv1 "github.com/zhelnovape/template/internal/generated/push/v1"
)

var (
	tripID   = uuid.MustParse("1f0a9c62-4a1c-4f2e-9d33-2a4bb0f0b111")
	driverID = uuid.MustParse("8860b315-ec86-42eb-a17c-7c163d721ff5")
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

type fakePush struct {
	pushv1.UnimplementedPushServiceServer

	handle func(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error)
}

func (f *fakePush) SendPush(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
	return f.handle(ctx, req)
}

func accept(context.Context, *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
	return &pushv1.SendPushResponse{MessageId: "m-1", AcceptedAt: timestamppb.Now()}, nil
}

func startServer(t *testing.T, handle func(context.Context, *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error)) string {
	t.Helper()

	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	srv := grpc.NewServer()
	pushv1.RegisterPushServiceServer(srv, &fakePush{handle: handle})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	return lis.Addr().String()
}

func newClient(t *testing.T, addr string, timeout time.Duration, tel push.Telemetry) *push.Client {
	t.Helper()

	if tel.TracerProvider == nil {
		tel.TracerProvider = sdktrace.NewTracerProvider()
	}
	if tel.MeterProvider == nil {
		tel.MeterProvider = sdkmetric.NewMeterProvider()
	}
	if tel.Propagator == nil {
		tel.Propagator = propagation.TraceContext{}
	}

	c, err := push.New(push.Config{Addr: addr, RequestTimeout: timeout}, tel)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	return c
}

func TestClient_RequestPosition_Accepted(t *testing.T) {
	t.Parallel()

	var got *pushv1.SendPushRequest
	addr := startServer(t, func(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
		got = req
		return accept(ctx, req)
	})

	err := newClient(t, addr, time.Second, push.Telemetry{}).RequestPosition(context.Background(), tripID, driverID)

	require.NoError(t, err)
	assert.NotEmpty(t, got.GetRequestId())
	assert.Equal(t, driverID.String(), got.GetRecipientId())
	assert.Equal(t, pushv1.PushKind_PUSH_KIND_REQUEST_POSITION, got.GetKind())
	assert.Equal(t, map[string]string{"trip_id": tripID.String()}, got.GetData())
}

func TestClient_RequestPosition_ErrorCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		code          codes.Code
		wantTemporary bool
	}{
		{code: codes.InvalidArgument},
		{code: codes.NotFound},
		{code: codes.Internal},
		{code: codes.Unavailable, wantTemporary: true},
		{code: codes.DeadlineExceeded, wantTemporary: true},
		{code: codes.ResourceExhausted, wantTemporary: true},
	}

	for _, tt := range tests {
		t.Run(tt.code.String(), func(t *testing.T) {
			t.Parallel()

			addr := startServer(t, func(context.Context, *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
				return nil, status.Error(tt.code, "nope")
			})

			err := newClient(t, addr, time.Second, push.Telemetry{}).RequestPosition(context.Background(), tripID, driverID)

			var callErr *push.CallError
			require.ErrorAs(t, err, &callErr)
			assert.Equal(t, tt.code, callErr.Code)
			assert.Equal(t, tt.wantTemporary, callErr.Temporary())
			assert.Contains(t, err.Error(), tt.code.String())
		})
	}
}

func TestClient_RequestPosition_Timeout(t *testing.T) {
	t.Parallel()

	addr := startServer(t, func(ctx context.Context, _ *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})

	err := newClient(t, addr, 50*time.Millisecond, push.Telemetry{}).RequestPosition(context.Background(), tripID, driverID)

	var callErr *push.CallError
	require.ErrorAs(t, err, &callErr)
	assert.Equal(t, codes.DeadlineExceeded, callErr.Code)
	assert.True(t, callErr.Temporary())
}

func TestClient_RequestPosition_ServerDown(t *testing.T) {
	t.Parallel()

	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())

	err = newClient(t, addr, time.Second, push.Telemetry{}).RequestPosition(context.Background(), tripID, driverID)

	var callErr *push.CallError
	require.ErrorAs(t, err, &callErr)
	assert.Equal(t, codes.Unavailable, callErr.Code)
}

func TestClient_ReusesConnection(t *testing.T) {
	t.Parallel()

	var (
		mu    sync.Mutex
		peers []string
	)
	addr := startServer(t, func(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
		if p, ok := peer.FromContext(ctx); ok {
			mu.Lock()
			peers = append(peers, p.Addr.String())
			mu.Unlock()
		}
		return accept(ctx, req)
	})
	c := newClient(t, addr, time.Second, push.Telemetry{})

	for range 3 {
		require.NoError(t, c.RequestPosition(context.Background(), tripID, driverID))
	}

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, peers, 3)
	assert.Equal(t, peers[0], peers[1])
	assert.Equal(t, peers[0], peers[2])
}

func TestClient_PropagatesTraceContextAndCreatesSpan(t *testing.T) {
	t.Parallel()

	var traceparent string
	addr := startServer(t, func(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
		if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get("traceparent")) > 0 {
			traceparent = md.Get("traceparent")[0]
		}
		return accept(ctx, req)
	})

	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	c := newClient(t, addr, time.Second, push.Telemetry{TracerProvider: tp})

	ctx, parent := tp.Tracer("test").Start(context.Background(), "worker")
	require.NoError(t, c.RequestPosition(ctx, tripID, driverID))
	parent.End()

	assert.Contains(t, traceparent, parent.SpanContext().TraceID().String())
	ended := spans.Ended()
	require.Len(t, ended, 2)
	assert.Equal(t, "tripgo.push.v1.PushService/SendPush", ended[0].Name())
	assert.Equal(t, parent.SpanContext().SpanID(), ended[0].Parent().SpanID())
}

func TestClient_RecordsDurationMetricWithStatusCode(t *testing.T) {
	t.Parallel()

	addr := startServer(t, func(context.Context, *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
		return nil, status.Error(codes.ResourceExhausted, "slow down")
	})
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	c := newClient(t, addr, time.Second, push.Telemetry{MeterProvider: mp})

	require.Error(t, c.RequestPosition(context.Background(), tripID, driverID))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	require.Len(t, rm.ScopeMetrics[0].Metrics, 1)
	m := rm.ScopeMetrics[0].Metrics[0]
	assert.Equal(t, "rpc.client.duration", m.Name)

	hist, ok := m.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, hist.DataPoints, 1)
	code, _ := hist.DataPoints[0].Attributes.Value("rpc.grpc.status_code")
	assert.Equal(t, int64(codes.ResourceExhausted), code.AsInt64())
	method, _ := hist.DataPoints[0].Attributes.Value("rpc.method")
	assert.Equal(t, "tripgo.push.v1.PushService/SendPush", method.AsString())
}
