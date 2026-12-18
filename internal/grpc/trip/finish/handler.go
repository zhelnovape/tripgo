package finish

import (
	"context"
	"log/slog"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpcerror"
	tripgrpc "github.com/zhelnovape/template/internal/grpc/trip"
)

type Handler struct {
	usecase tripFinisher
	logger  *slog.Logger
}

func New(usecase tripFinisher, logger *slog.Logger) *Handler {
	return &Handler{usecase: usecase, logger: logger}
}

func (h *Handler) Handle(ctx context.Context, req *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	id, err := tripgrpc.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	t, err := h.usecase.Execute(ctx, id)
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	return tripgrpc.TripToProto(t), nil
}
