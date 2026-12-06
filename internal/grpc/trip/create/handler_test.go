package create_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpctest"
	"github.com/zhelnovape/template/internal/grpc/trip/create"
	"github.com/zhelnovape/template/internal/model"
)

func validRequest() *tripv1.CreateTripRequest {
	return &tripv1.CreateTripRequest{
		UserId:     uuid.NewString(),
		DriverId:   uuid.NewString(),
		StartPoint: &tripv1.Coordinates{Latitude: 56.8389, Longitude: 60.6057},
		EndPoint:   &tripv1.Coordinates{Latitude: 56.7431, Longitude: 60.8027},
		Price:      1450,
	}
}

func newHandler(t *testing.T) (*create.Handler, *MocktripCreator) {
	t.Helper()

	usecase := NewMocktripCreator(gomock.NewController(t))
	return create.New(usecase, slog.New(slog.DiscardHandler)), usecase
}

func TestHandler_OK(t *testing.T) {
	t.Parallel()

	h, usecase := newHandler(t)
	req := validRequest()
	created := grpctest.NewTrip(t)

	usecase.EXPECT().Execute(gomock.Any(), model.CreateTrip{
		UserID:   uuid.MustParse(req.GetUserId()),
		DriverID: uuid.MustParse(req.GetDriverId()),
		Start:    created.Start,
		End:      created.End,
		Price:    1450,
	}).Return(created, nil)

	got, err := h.Handle(context.Background(), req)

	require.NoError(t, err)
	assert.Equal(t, created.ID.String(), got.GetId())
	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_ACTIVE, got.GetStatus())
}

func TestHandler_InvalidRequest(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*tripv1.CreateTripRequest){
		"bad user id":     func(r *tripv1.CreateTripRequest) { r.UserId = "42" },
		"empty driver id": func(r *tripv1.CreateTripRequest) { r.DriverId = "" },
		"no start point":  func(r *tripv1.CreateTripRequest) { r.StartPoint = nil },
		"no end point":    func(r *tripv1.CreateTripRequest) { r.EndPoint = nil },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h, _ := newHandler(t)
			req := validRequest()
			mutate(req)

			_, err := h.Handle(context.Background(), req)

			grpctest.RequireCode(t, err, codes.InvalidArgument)
		})
	}
}

func TestHandler_UsecaseErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			h, usecase := newHandler(t)
			usecase.EXPECT().Execute(gomock.Any(), gomock.Any()).Return(nil, tc.Err)

			_, err := h.Handle(context.Background(), validRequest())

			grpctest.RequireCode(t, err, tc.Code)
		})
	}
}
