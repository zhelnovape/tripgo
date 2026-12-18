package listpositions_test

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

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpctest"
	"github.com/zhelnovape/template/internal/grpc/trip/listpositions"
)

func newHandler(t *testing.T) (*listpositions.Handler, *MockpositionLister) {
	t.Helper()

	usecase := NewMockpositionLister(gomock.NewController(t))
	return listpositions.New(usecase, slog.New(slog.DiscardHandler)), usecase
}

func TestHandler_OK(t *testing.T) {
	t.Parallel()

	h, usecase := newHandler(t)
	tripID := uuid.New()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	usecase.EXPECT().Execute(gomock.Any(), tripID).Return([]domain.Position{
		{ID: 1, TripID: tripID, RecordedAt: now},
		{ID: 2, TripID: tripID, RecordedAt: now.Add(time.Minute)},
	}, nil)

	got, err := h.Handle(context.Background(), &tripv1.ListPositionsRequest{TripId: tripID.String()})

	require.NoError(t, err)
	require.Len(t, got.GetPositions(), 2)
	assert.Equal(t, int64(2), got.GetPositions()[1].GetId())
}

func TestHandler_Empty(t *testing.T) {
	t.Parallel()

	h, usecase := newHandler(t)
	tripID := uuid.New()
	usecase.EXPECT().Execute(gomock.Any(), tripID).Return(nil, nil)

	got, err := h.Handle(context.Background(), &tripv1.ListPositionsRequest{TripId: tripID.String()})

	require.NoError(t, err)
	assert.Empty(t, got.GetPositions())
}

func TestHandler_InvalidID(t *testing.T) {
	t.Parallel()

	h, _ := newHandler(t)

	_, err := h.Handle(context.Background(), &tripv1.ListPositionsRequest{TripId: "42"})

	grpctest.RequireCode(t, err, codes.InvalidArgument)
}

func TestHandler_UsecaseErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			h, usecase := newHandler(t)
			usecase.EXPECT().Execute(gomock.Any(), gomock.Any()).Return(nil, tc.Err)

			_, err := h.Handle(context.Background(), &tripv1.ListPositionsRequest{TripId: uuid.NewString()})

			grpctest.RequireCode(t, err, tc.Code)
		})
	}
}
