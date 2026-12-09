package service

import (
	"context"

	"google.golang.org/grpc"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
)

type Service struct {
	tripv1.UnimplementedTripServiceServer

	create        createHandler
	get           getHandler
	finish        finishHandler
	addPosition   addPositionHandler
	listPositions listPositionsHandler
	watch         watchHandler
}

func New(
	create createHandler,
	get getHandler,
	finish finishHandler,
	addPosition addPositionHandler,
	listPositions listPositionsHandler,
	watch watchHandler,
) *Service {
	return &Service{
		create:        create,
		get:           get,
		finish:        finish,
		addPosition:   addPosition,
		listPositions: listPositions,
		watch:         watch,
	}
}

func (s *Service) CreateTrip(ctx context.Context, req *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	return s.create.Handle(ctx, req)
}

func (s *Service) GetTrip(ctx context.Context, req *tripv1.GetTripRequest) (*tripv1.Trip, error) {
	return s.get.Handle(ctx, req)
}

func (s *Service) FinishTrip(ctx context.Context, req *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	return s.finish.Handle(ctx, req)
}

func (s *Service) AddPosition(ctx context.Context, req *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	return s.addPosition.Handle(ctx, req)
}

func (s *Service) ListPositions(ctx context.Context, req *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	return s.listPositions.Handle(ctx, req)
}

func (s *Service) WatchTripPositions(req *tripv1.WatchTripPositionsRequest, stream grpc.ServerStreamingServer[tripv1.Position]) error {
	return s.watch.Handle(stream.Context(), req, stream.Send)
}
