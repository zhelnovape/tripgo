package grpctest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	domain "github.com/zhelnovape/template/internal/domain/trip"
)

type ErrorCase struct {
	Name string
	Err  error
	Code codes.Code
}

func ErrorCases() []ErrorCase {
	return []ErrorCase{
		{Name: "validation", Err: &domain.ValidationError{Field: "price", Reason: "must not be negative"}, Code: codes.InvalidArgument},
		{Name: "wrapped validation", Err: fmt.Errorf("new trip: %w", &domain.ValidationError{Field: "price", Reason: "x"}), Code: codes.InvalidArgument},
		{Name: "not found", Err: fmt.Errorf("get trip: %w", domain.ErrTripNotFound), Code: codes.NotFound},
		{Name: "completed", Err: domain.ErrTripCompleted, Code: codes.FailedPrecondition},
		{Name: "driver busy", Err: fmt.Errorf("save trip: %w", domain.ErrDriverBusy), Code: codes.AlreadyExists},
		{Name: "canceled", Err: fmt.Errorf("get trip: %w", context.Canceled), Code: codes.Canceled},
		{Name: "deadline exceeded", Err: fmt.Errorf("get trip: %w", context.DeadlineExceeded), Code: codes.DeadlineExceeded},
		{Name: "internal", Err: errors.New("connection refused"), Code: codes.Internal},
	}
}

func NewTrip(t *testing.T) *domain.Trip {
	t.Helper()

	trip, err := domain.New(
		uuid.New(),
		uuid.New(),
		domain.Point{Latitude: 56.8389, Longitude: 60.6057},
		domain.Point{Latitude: 56.7431, Longitude: 60.8027},
		1450,
		time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC),
	)
	require.NoError(t, err)
	return trip
}

func RequireCode(t *testing.T, err error, want codes.Code) {
	t.Helper()

	require.Error(t, err)
	require.Equal(t, want, status.Code(err), err.Error())
}
