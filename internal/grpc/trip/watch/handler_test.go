package watch_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpctest"
	"github.com/zhelnovape/template/internal/grpc/trip/watch"
	"github.com/zhelnovape/template/internal/infra/hub"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

type fixture struct {
	handler    *watch.Handler
	hub        *hub.Hub
	trips      *MocktripGetter
	subscribed chan struct{}
}

func newFixture(t *testing.T, buffer int) *fixture {
	t.Helper()

	h := hub.New(buffer)
	trips := NewMocktripGetter(gomock.NewController(t))
	return &fixture{
		handler:    watch.New(trips, h, slog.New(slog.DiscardHandler)),
		hub:        h,
		trips:      trips,
		subscribed: make(chan struct{}),
	}
}

func (f *fixture) expectActiveTrip(t *testing.T) *domain.Trip {
	t.Helper()

	active := grpctest.NewTrip(t)
	f.trips.EXPECT().Execute(gomock.Any(), active.ID).DoAndReturn(
		func(context.Context, uuid.UUID) (*domain.Trip, error) {
			close(f.subscribed)
			return active, nil
		},
	)
	return active
}

func (f *fixture) run(ctx context.Context, tripID uuid.UUID, send func(*tripv1.Position) error) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- f.handler.Handle(ctx, &tripv1.WatchTripPositionsRequest{TripId: tripID.String()}, send)
	}()
	return done
}

func (f *fixture) awaitSubscribed(t *testing.T) {
	t.Helper()

	select {
	case <-f.subscribed:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not subscribe")
	}
}

func awaitResult(t *testing.T, done <-chan error) error {
	t.Helper()

	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return")
		return nil
	}
}

func position(tripID uuid.UUID, id int64) *domain.Position {
	return &domain.Position{
		ID:         id,
		TripID:     tripID,
		Point:      domain.Point{Latitude: 56.8, Longitude: 60.6},
		RecordedAt: time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC),
	}
}

func TestHandler_InvalidID(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 1)

	err := f.handler.Handle(context.Background(), &tripv1.WatchTripPositionsRequest{TripId: "42"}, nil)

	grpctest.RequireCode(t, err, codes.InvalidArgument)
}

func TestHandler_TripErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, 1)
			id := uuid.New()
			f.trips.EXPECT().Execute(gomock.Any(), id).Return(nil, tc.Err)

			err := f.handler.Handle(context.Background(), &tripv1.WatchTripPositionsRequest{TripId: id.String()}, nil)

			grpctest.RequireCode(t, err, tc.Code)
			assert.Zero(t, f.hub.Subscribers(id))
		})
	}
}

func TestHandler_CompletedTrip(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 1)
	completed := grpctest.NewTrip(t)
	require.NoError(t, completed.Finish(time.Date(2026, 10, 28, 13, 0, 0, 0, time.UTC)))
	f.trips.EXPECT().Execute(gomock.Any(), completed.ID).Return(completed, nil)

	err := f.handler.Handle(context.Background(), &tripv1.WatchTripPositionsRequest{TripId: completed.ID.String()}, nil)

	grpctest.RequireCode(t, err, codes.FailedPrecondition)
	assert.Zero(t, f.hub.Subscribers(completed.ID))
}

func TestHandler_SubscribeFails(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		code codes.Code
	}{
		{name: "hub closed", err: hub.ErrClosed, code: codes.Unavailable},
		{name: "other", err: errors.New("boom"), code: codes.Internal},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctrl := gomock.NewController(t)
			subscribers := NewMocksubscriber(ctrl)
			subscribers.EXPECT().Subscribe(gomock.Any()).Return(nil, tc.err)
			h := watch.New(NewMocktripGetter(ctrl), subscribers, slog.New(slog.DiscardHandler))

			err := h.Handle(context.Background(), &tripv1.WatchTripPositionsRequest{TripId: uuid.NewString()}, nil)

			grpctest.RequireCode(t, err, tc.code)
		})
	}
}

func TestHandler_StreamsPositionsUntilTripFinishes(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 4)
	active := f.expectActiveTrip(t)
	received := make(chan *tripv1.Position, 4)
	done := f.run(context.Background(), active.ID, func(p *tripv1.Position) error {
		received <- p
		return nil
	})
	f.awaitSubscribed(t)

	f.hub.Publish(position(active.ID, 1))
	f.hub.Publish(position(active.ID, 2))
	assert.EqualValues(t, 1, (<-received).GetId())
	assert.EqualValues(t, 2, (<-received).GetId())

	f.hub.CloseTrip(active.ID)

	require.NoError(t, awaitResult(t, done))
	assert.Zero(t, f.hub.Subscribers(active.ID))
}

func TestHandler_ClientGoneReleasesSubscription(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 1)
	active := f.expectActiveTrip(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := f.run(ctx, active.ID, func(*tripv1.Position) error { return nil })
	f.awaitSubscribed(t)

	cancel()

	grpctest.RequireCode(t, awaitResult(t, done), codes.Canceled)
	assert.Zero(t, f.hub.Subscribers(active.ID))
}

func TestHandler_SendErrorEndsStream(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 1)
	active := f.expectActiveTrip(t)
	sendErr := errors.New("transport is closing")
	done := f.run(context.Background(), active.ID, func(*tripv1.Position) error { return sendErr })
	f.awaitSubscribed(t)

	f.hub.Publish(position(active.ID, 1))

	require.ErrorIs(t, awaitResult(t, done), sendErr)
	assert.Zero(t, f.hub.Subscribers(active.ID))
}

func TestHandler_SlowClientIsDisconnected(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 1)
	active := f.expectActiveTrip(t)
	release := make(chan struct{})
	done := f.run(context.Background(), active.ID, func(*tripv1.Position) error {
		<-release
		return nil
	})
	f.awaitSubscribed(t)

	for i := int64(1); i <= 3; i++ {
		f.hub.Publish(position(active.ID, i))
	}
	close(release)

	grpctest.RequireCode(t, awaitResult(t, done), codes.ResourceExhausted)
	assert.Zero(t, f.hub.Subscribers(active.ID))
}

func TestHandler_ServiceShutdown(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 1)
	active := f.expectActiveTrip(t)
	done := f.run(context.Background(), active.ID, func(*tripv1.Position) error { return nil })
	f.awaitSubscribed(t)

	f.hub.Close()

	grpctest.RequireCode(t, awaitResult(t, done), codes.Unavailable)
}
