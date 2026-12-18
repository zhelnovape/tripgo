package addposition_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpctest"
	"github.com/zhelnovape/template/internal/grpc/trip/addposition"
	"github.com/zhelnovape/template/internal/model"
)

var recordedAt = time.Date(2026, 8, 24, 12, 5, 0, 0, time.UTC)

func validRequest() *tripv1.AddPositionRequest {
	return &tripv1.AddPositionRequest{
		TripId:      uuid.NewString(),
		Coordinates: &tripv1.Coordinates{Latitude: 56.8, Longitude: 60.6},
		RecordedAt:  timestamppb.New(recordedAt),
	}
}

func newHandler(t *testing.T) (*addposition.Handler, *MockpositionSaver) {
	t.Helper()

	usecase := NewMockpositionSaver(gomock.NewController(t))
	return addposition.New(usecase, slog.New(slog.DiscardHandler)), usecase
}

func TestHandler_OK(t *testing.T) {
	t.Parallel()

	h, usecase := newHandler(t)
	req := validRequest()
	tripID := uuid.MustParse(req.GetTripId())
	point := domain.Point{Latitude: 56.8, Longitude: 60.6}

	usecase.EXPECT().
		Execute(gomock.Any(), model.SavePosition{TripID: tripID, Point: point, RecordedAt: recordedAt}).
		Return(&domain.Position{ID: 5, TripID: tripID, Point: point, RecordedAt: recordedAt}, nil)

	got, err := h.Handle(context.Background(), req)

	require.NoError(t, err)
	assert.Equal(t, int64(5), got.GetId())
	assert.Equal(t, tripID.String(), got.GetTripId())
	assert.True(t, recordedAt.Equal(got.GetRecordedAt().AsTime()))
}

func TestHandler_MissingRecordedAtGoesToDomain(t *testing.T) {
	t.Parallel()

	h, usecase := newHandler(t)
	req := validRequest()
	req.RecordedAt = nil

	usecase.EXPECT().
		Execute(gomock.Any(), gomock.Cond(func(in model.SavePosition) bool { return in.RecordedAt.IsZero() })).
		Return(nil, &domain.ValidationError{Field: "recorded_at", Reason: "is required"})

	_, err := h.Handle(context.Background(), req)

	grpctest.RequireCode(t, err, codes.InvalidArgument)
}

func TestHandler_InvalidRequest(t *testing.T) {
	t.Parallel()

	tests := map[string]func(*tripv1.AddPositionRequest){
		"bad trip id":    func(r *tripv1.AddPositionRequest) { r.TripId = "42" },
		"no coordinates": func(r *tripv1.AddPositionRequest) { r.Coordinates = nil },
		"bad timestamp": func(r *tripv1.AddPositionRequest) {
			r.RecordedAt = &timestamppb.Timestamp{Seconds: 1 << 60}
		},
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
