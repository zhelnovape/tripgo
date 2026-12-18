package create

import (
	"context"
	"log/slog"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	"github.com/zhelnovape/template/internal/grpc/grpcerror"
	tripgrpc "github.com/zhelnovape/template/internal/grpc/trip"
	"github.com/zhelnovape/template/internal/model"
)

type Handler struct {
	usecase tripCreator
	logger  *slog.Logger
}

func New(usecase tripCreator, logger *slog.Logger) *Handler {
	return &Handler{usecase: usecase, logger: logger}
}

func (h *Handler) Handle(ctx context.Context, req *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	in, err := toModel(req)
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	t, err := h.usecase.Execute(ctx, in)
	if err != nil {
		return nil, grpcerror.Write(ctx, h.logger, err)
	}

	return tripgrpc.TripToProto(t), nil
}

func toModel(req *tripv1.CreateTripRequest) (model.CreateTrip, error) {
	userID, err := tripgrpc.ParseID("user_id", req.GetUserId())
	if err != nil {
		return model.CreateTrip{}, err
	}
	driverID, err := tripgrpc.ParseID("driver_id", req.GetDriverId())
	if err != nil {
		return model.CreateTrip{}, err
	}
	start, err := tripgrpc.PointFromProto("start_point", req.GetStartPoint())
	if err != nil {
		return model.CreateTrip{}, err
	}
	end, err := tripgrpc.PointFromProto("end_point", req.GetEndPoint())
	if err != nil {
		return model.CreateTrip{}, err
	}

	return model.CreateTrip{
		UserID:   userID,
		DriverID: driverID,
		Start:    start,
		End:      end,
		Price:    req.GetPrice(),
	}, nil
}
