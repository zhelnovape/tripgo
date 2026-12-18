package grpcerror

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/zhelnovape/template/internal/domain/trip"
)

func Code(err error) codes.Code {
	var validationErr *trip.ValidationError

	switch {
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	case errors.As(err, &validationErr):
		return codes.InvalidArgument
	case errors.Is(err, trip.ErrTripNotFound):
		return codes.NotFound
	case errors.Is(err, trip.ErrTripCompleted):
		return codes.FailedPrecondition
	case errors.Is(err, trip.ErrDriverBusy):
		return codes.AlreadyExists
	default:
		return codes.Internal
	}
}

func Status(err error) error {
	code := Code(err)

	var validationErr *trip.ValidationError

	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(code, "request was canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(code, "request deadline exceeded")
	case errors.As(err, &validationErr):
		return status.Error(code, validationErr.Error())
	case errors.Is(err, trip.ErrTripNotFound):
		return status.Error(code, "trip was not found")
	case errors.Is(err, trip.ErrTripCompleted):
		return status.Error(code, "operation is not allowed for a completed trip")
	case errors.Is(err, trip.ErrDriverBusy):
		return status.Error(code, "driver already has an active trip")
	default:
		return status.Error(code, "internal server error")
	}
}

func Write(ctx context.Context, logger *slog.Logger, err error) error {
	if Code(err) == codes.Internal {
		logger.ErrorContext(ctx, "request failed", "error", err)
	}
	return Status(err)
}
