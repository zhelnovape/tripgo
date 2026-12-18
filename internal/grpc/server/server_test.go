package server_test

import (
	"context"
	"log/slog"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/interceptor"
	"github.com/zhelnovape/template/internal/grpc/server"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

type fakeTrips struct {
	tripv1.UnimplementedTripServiceServer

	started chan struct{}
	release chan struct{}
	panics  bool
}

func (f *fakeTrips) GetTrip(ctx context.Context, req *tripv1.GetTripRequest) (*tripv1.Trip, error) {
	if f.panics {
		panic("boom")
	}
	if f.started != nil {
		close(f.started)
		select {
		case <-f.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &tripv1.Trip{Id: req.GetTripId()}, nil
}

type env struct {
	srv    *server.Server
	conn   *grpc.ClientConn
	served chan error
}

func start(t *testing.T, trips *fakeTrips) *env {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	srv := server.New(trips, logger, server.Interceptors{Unary: []grpc.UnaryServerInterceptor{interceptor.Recover(logger)}})

	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return &env{srv: srv, conn: conn, served: served}
}

func (e *env) shutdown(t *testing.T) {
	t.Helper()

	require.NoError(t, e.srv.Shutdown(context.Background()))
	require.NoError(t, <-e.served)
}

func TestServer_TraceContinuesFromClientSpan(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	propagator := propagation.TraceContext{}
	logger := slog.New(slog.DiscardHandler)
	srv := server.New(&fakeTrips{}, logger, server.Interceptors{
		Unary: []grpc.UnaryServerInterceptor{interceptor.Tracing(tp, propagator), interceptor.Recover(logger)},
	})

	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()

	conn, err := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(interceptor.ClientTracing(tp, propagator)),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	ctx, root := tp.Tracer("test").Start(context.Background(), "caller")
	_, err = tripv1.NewTripServiceClient(conn).GetTrip(ctx, &tripv1.GetTripRequest{TripId: "x"})
	root.End()
	require.NoError(t, err)

	byKind := map[trace.SpanKind]sdktrace.ReadOnlySpan{}
	for _, span := range spans.Ended() {
		byKind[span.SpanKind()] = span
	}
	client, serverSpan := byKind[trace.SpanKindClient], byKind[trace.SpanKindServer]
	require.NotNil(t, client)
	require.NotNil(t, serverSpan)

	assert.Equal(t, root.SpanContext().TraceID(), client.SpanContext().TraceID())
	assert.Equal(t, root.SpanContext().TraceID(), serverSpan.SpanContext().TraceID())
	assert.Equal(t, root.SpanContext().SpanID(), client.Parent().SpanID())
	assert.Equal(t, client.SpanContext().SpanID(), serverSpan.Parent().SpanID())

	require.NoError(t, srv.Shutdown(context.Background()))
	require.NoError(t, <-served)
}

func TestServer_Health(t *testing.T) {
	e := start(t, &fakeTrips{})
	client := healthpb.NewHealthClient(e.conn)

	for _, service := range []string{"", tripv1.TripService_ServiceDesc.ServiceName} {
		resp, err := client.Check(context.Background(), &healthpb.HealthCheckRequest{Service: service})
		require.NoError(t, err)
		assert.Equal(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus())
	}

	e.shutdown(t)
}

func TestServer_Reflection(t *testing.T) {
	e := start(t, &fakeTrips{})

	stream, err := reflectionpb.NewServerReflectionClient(e.conn).ServerReflectionInfo(context.Background())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&reflectionpb.ServerReflectionRequest{
		MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{ListServices: ""},
	}))
	resp, err := stream.Recv()
	require.NoError(t, err)
	require.NoError(t, stream.CloseSend())

	services := resp.GetListServicesResponse().GetService()
	names := make([]string, 0, len(services))
	for _, svc := range services {
		names = append(names, svc.GetName())
	}
	assert.Contains(t, names, tripv1.TripService_ServiceDesc.ServiceName)

	e.shutdown(t)
}

func TestServer_PanicBecomesInternal(t *testing.T) {
	e := start(t, &fakeTrips{panics: true})

	_, err := tripv1.NewTripServiceClient(e.conn).GetTrip(context.Background(), &tripv1.GetTripRequest{TripId: "x"})

	assert.Equal(t, codes.Internal, status.Code(err))

	e.shutdown(t)
}

func TestServer_GracefulShutdownWaitsForInflightCall(t *testing.T) {
	trips := &fakeTrips{started: make(chan struct{}), release: make(chan struct{})}
	e := start(t, trips)

	callErr := make(chan error, 1)
	go func() {
		_, err := tripv1.NewTripServiceClient(e.conn).GetTrip(context.Background(), &tripv1.GetTripRequest{TripId: "x"})
		callErr <- err
	}()
	<-trips.started

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- e.srv.Shutdown(context.Background()) }()

	select {
	case err := <-shutdownErr:
		t.Fatalf("shutdown returned before the in-flight call finished: %v", err)
	default:
	}

	close(trips.release)

	require.NoError(t, <-callErr)
	require.NoError(t, <-shutdownErr)
	require.NoError(t, <-e.served)
}

func TestServer_ShutdownForcesStopWhenContextExpires(t *testing.T) {
	trips := &fakeTrips{started: make(chan struct{}), release: make(chan struct{})}
	e := start(t, trips)

	callErr := make(chan error, 1)
	go func() {
		_, err := tripv1.NewTripServiceClient(e.conn).GetTrip(context.Background(), &tripv1.GetTripRequest{TripId: "x"})
		callErr <- err
	}()
	<-trips.started

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := e.srv.Shutdown(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, codes.Unavailable, status.Code(<-callErr))
	require.NoError(t, <-e.served)
}
