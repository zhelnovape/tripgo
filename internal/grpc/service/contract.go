package service

import (
	"context"

	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
)

type (
	createHandler interface {
		Handle(ctx context.Context, req *tripv1.CreateTripRequest) (*tripv1.Trip, error)
	}

	getHandler interface {
		Handle(ctx context.Context, req *tripv1.GetTripRequest) (*tripv1.Trip, error)
	}

	finishHandler interface {
		Handle(ctx context.Context, req *tripv1.FinishTripRequest) (*tripv1.Trip, error)
	}

	addPositionHandler interface {
		Handle(ctx context.Context, req *tripv1.AddPositionRequest) (*tripv1.Position, error)
	}

	listPositionsHandler interface {
		Handle(ctx context.Context, req *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error)
	}

	watchHandler interface {
		Handle(ctx context.Context, req *tripv1.WatchTripPositionsRequest, send func(*tripv1.Position) error) error
	}
)
