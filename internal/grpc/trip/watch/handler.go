package watch

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpcerror"
	tripgrpc "github.com/zhelnovape/template/internal/grpc/trip"
	"github.com/zhelnovape/template/internal/infra/hub"
)

type Handler struct {
	trips       tripGetter
	subscribers subscriber
	logger      *slog.Logger
}

func New(trips tripGetter, subscribers subscriber, logger *slog.Logger) *Handler {
	return &Handler{trips: trips, subscribers: subscribers, logger: logger}
}

func (h *Handler) Handle(ctx context.Context, req *tripv1.WatchTripPositionsRequest, send func(*tripv1.Position) error) error {
	tripID, err := tripgrpc.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return grpcerror.Write(ctx, h.logger, err)
	}

	sub, err := h.subscribers.Subscribe(tripID)
	if err != nil {
		return h.closedStatus(err)
	}
	defer sub.Close()

	t, err := h.trips.Execute(ctx, tripID)
	if err != nil {
		return grpcerror.Write(ctx, h.logger, err)
	}
	if t.Status == domain.StatusCompleted {
		return grpcerror.Write(ctx, h.logger, domain.ErrTripCompleted)
	}

	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case p, ok := <-sub.Positions():
			if !ok {
				return h.closedStatus(sub.Err())
			}
			if err := send(tripgrpc.PositionToProto(p)); err != nil {
				return err
			}
		}
	}
}

func (h *Handler) closedStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hub.ErrSlowSubscriber):
		return status.Error(codes.ResourceExhausted, "client is too slow to keep up with positions")
	case errors.Is(err, hub.ErrClosed):
		return status.Error(codes.Unavailable, "service is shutting down")
	default:
		return status.Error(codes.Internal, "internal server error")
	}
}
