package server_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/interceptor"
	"github.com/zhelnovape/template/internal/grpc/server"
	"github.com/zhelnovape/template/internal/grpc/service"
	"github.com/zhelnovape/template/internal/grpc/trip/watch"
	"github.com/zhelnovape/template/internal/infra/hub"
)

type streamEnv struct {
	srv    *server.Server
	conn   *grpc.ClientConn
	hub    *hub.Hub
	tripID uuid.UUID
	served chan error
}

type activeTrips struct{ id uuid.UUID }

func (a activeTrips) Execute(context.Context, uuid.UUID) (*domain.Trip, error) {
	return &domain.Trip{ID: a.id, Status: domain.StatusActive}, nil
}

func startStreaming(t *testing.T, buffer int, panicking bool) *streamEnv {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	tripID := uuid.New()
	h := hub.New(buffer)

	var watcher interface {
		Handle(ctx context.Context, req *tripv1.WatchTripPositionsRequest, send func(*tripv1.Position) error) error
	} = watch.New(activeTrips{id: tripID}, h, logger)
	if panicking {
		watcher = panicWatcher{}
	}

	svc := service.New(nil, nil, nil, nil, nil, watcher)
	srv := server.New(svc, logger, server.Interceptors{
		Stream: []grpc.StreamServerInterceptor{interceptor.StreamRecover(logger)},
	})

	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return &streamEnv{srv: srv, conn: conn, hub: h, tripID: tripID, served: served}
}

type panicWatcher struct{}

func (panicWatcher) Handle(context.Context, *tripv1.WatchTripPositionsRequest, func(*tripv1.Position) error) error {
	panic("boom")
}

func (e *streamEnv) shutdown(t *testing.T) {
	t.Helper()

	e.hub.Close()
	require.NoError(t, e.srv.Shutdown(context.Background()))
	require.NoError(t, <-e.served)
}

func (e *streamEnv) watch(t *testing.T, ctx context.Context) grpc.ServerStreamingClient[tripv1.Position] {
	t.Helper()

	stream, err := tripv1.NewTripServiceClient(e.conn).WatchTripPositions(
		ctx, &tripv1.WatchTripPositionsRequest{TripId: e.tripID.String()},
	)
	require.NoError(t, err)
	return stream
}

func (e *streamEnv) awaitSubscribers(t *testing.T, n int) {
	t.Helper()

	require.Eventually(t, func() bool { return e.hub.Subscribers(e.tripID) == n }, 5*time.Second, time.Millisecond)
}

func (e *streamEnv) publish(id int64) {
	e.hub.Publish(&domain.Position{ID: id, TripID: e.tripID, RecordedAt: time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)})
}

func TestStream_AllSubscribersReceivePositionsAndStreamEndsWhenTripFinishes(t *testing.T) {
	e := startStreaming(t, 8, false)
	first, second := e.watch(t, context.Background()), e.watch(t, context.Background())
	e.awaitSubscribers(t, 2)

	e.publish(1)
	e.publish(2)

	for _, stream := range []grpc.ServerStreamingClient[tripv1.Position]{first, second} {
		for want := int64(1); want <= 2; want++ {
			p, err := stream.Recv()
			require.NoError(t, err)
			assert.Equal(t, want, p.GetId())
		}
	}

	e.hub.CloseTrip(e.tripID)

	for _, stream := range []grpc.ServerStreamingClient[tripv1.Position]{first, second} {
		_, err := stream.Recv()
		assert.Equal(t, io.EOF, err)
	}

	e.shutdown(t)
	assert.Zero(t, e.hub.Subscribers(e.tripID))
}

func TestStream_ClientCancelReleasesSubscription(t *testing.T) {
	e := startStreaming(t, 8, false)
	ctx, cancel := context.WithCancel(context.Background())
	stream := e.watch(t, ctx)
	e.awaitSubscribers(t, 1)

	cancel()
	_, err := stream.Recv()
	assert.Equal(t, codes.Canceled, status.Code(err))

	e.awaitSubscribers(t, 0)
	e.shutdown(t)
}

func TestStream_SlowClientIsDisconnectedAndDoesNotBlockOthers(t *testing.T) {
	e := startStreaming(t, 2, false)
	slow, fast := e.watch(t, context.Background()), e.watch(t, context.Background())
	e.awaitSubscribers(t, 2)

	const limit = 200000
	published := int64(0)
	for published < limit && e.hub.Subscribers(e.tripID) == 2 {
		published++
		e.publish(published)

		p, err := fast.Recv()
		require.NoError(t, err)
		require.Equal(t, published, p.GetId())
	}
	require.Equal(t, 1, e.hub.Subscribers(e.tripID), "slow subscriber was not disconnected")

	var err error
	for err == nil {
		_, err = slow.Recv()
	}
	assert.Equal(t, codes.ResourceExhausted, status.Code(err))

	e.publish(published + 1)
	p, err := fast.Recv()
	require.NoError(t, err)
	assert.Equal(t, published+1, p.GetId())

	e.shutdown(t)
}

func TestStream_ShutdownEndsOpenStreamsWithUnavailable(t *testing.T) {
	e := startStreaming(t, 1, false)
	stream := e.watch(t, context.Background())
	e.awaitSubscribers(t, 1)

	e.hub.Close()

	_, err := stream.Recv()
	assert.Equal(t, codes.Unavailable, status.Code(err))
	require.NoError(t, e.srv.Shutdown(context.Background()))
	require.NoError(t, <-e.served)
}

func TestStream_PanicBecomesInternal(t *testing.T) {
	e := startStreaming(t, 1, true)
	stream := e.watch(t, context.Background())

	_, err := stream.Recv()

	assert.Equal(t, codes.Internal, status.Code(err))
	e.shutdown(t)
}
