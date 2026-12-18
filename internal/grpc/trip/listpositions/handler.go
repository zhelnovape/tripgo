package listpositions

import (
	"context"
	"log/slog"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpcerror"
	tripgrpc "github.com/zhelnovape/template/internal/grpc/trip"
)

type Handler struct {
	usecase positionLister
	logger  *slog.Logger
}

func New(usecase positionLister, logger *slog.Logger) *Handler {
	return &Handler{usecase: usecase, logger: logger}
}

func (h *Handler) Handle(ctx context.Context, req *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	tripID, err := tripgrpc.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	positions, err := h.usecase.Execute(ctx, tripID)
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	return &tripv1.ListPositionsResponse{Positions: tripgrpc.PositionsToProto(positions)}, nil
}
