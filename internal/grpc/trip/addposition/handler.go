package addposition

import (
	"context"
	"log/slog"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpcerror"
	tripgrpc "github.com/zhelnovape/template/internal/grpc/trip"
	"github.com/zhelnovape/template/internal/model"
)

type Handler struct {
	usecase positionSaver
	logger  *slog.Logger
}

func New(usecase positionSaver, logger *slog.Logger) *Handler {
	return &Handler{usecase: usecase, logger: logger}
}

func (h *Handler) Handle(ctx context.Context, req *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	in, err := toModel(req)
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	p, err := h.usecase.Execute(ctx, in)
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	return tripgrpc.PositionToProto(p), nil
}

func toModel(req *tripv1.AddPositionRequest) (model.SavePosition, error) {
	tripID, err := tripgrpc.ParseID("trip_id", req.GetTripId())
	if err != nil {
		return model.SavePosition{}, err
	}
	point, err := tripgrpc.PointFromProto("coordinates", req.GetCoordinates())
	if err != nil {
		return model.SavePosition{}, err
	}
	recordedAt, err := tripgrpc.TimeFromProto("recorded_at", req.GetRecordedAt())
	if err != nil {
		return model.SavePosition{}, err
	}

	return model.SavePosition{TripID: tripID, Point: point, RecordedAt: recordedAt}, nil
}
