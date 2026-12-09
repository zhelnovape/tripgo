package finish_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpctest"
	"github.com/zhelnovape/template/internal/grpc/trip/finish"
)

func newHandler(t *testing.T) (*finish.Handler, *MocktripFinisher) {
	t.Helper()

	usecase := NewMocktripFinisher(gomock.NewController(t))
	return finish.New(usecase, slog.New(slog.DiscardHandler)), usecase
}

func TestHandler_OK(t *testing.T) {
	t.Parallel()

	h, usecase := newHandler(t)
	found := grpctest.NewTrip(t)
	require.NoError(t, found.Finish(found.StartedAt.Add(18*time.Minute)))
	usecase.EXPECT().Execute(gomock.Any(), found.ID).Return(found, nil)

	got, err := h.Handle(context.Background(), &tripv1.FinishTripRequest{TripId: found.ID.String()})

	require.NoError(t, err)
	assert.Equal(t, found.ID.String(), got.GetId())
	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_COMPLETED, got.GetStatus())
	assert.NotNil(t, got.GetFinishedAt())
}

func TestHandler_InvalidID(t *testing.T) {
	t.Parallel()

	h, _ := newHandler(t)

	_, err := h.Handle(context.Background(), &tripv1.FinishTripRequest{TripId: "42"})

	grpctest.RequireCode(t, err, codes.InvalidArgument)
}

func TestHandler_UsecaseErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			h, usecase := newHandler(t)
			found := grpctest.NewTrip(t)
			usecase.EXPECT().Execute(gomock.Any(), found.ID).Return(nil, tc.Err)

			_, err := h.Handle(context.Background(), &tripv1.FinishTripRequest{TripId: found.ID.String()})

			grpctest.RequireCode(t, err, tc.Code)
		})
	}
}
