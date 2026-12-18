//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=${GOFILE} -destination=mocks_test.go -package=${GOPACKAGE}_test
package createtrip

import (
	"context"

	"github.com/google/uuid"

	"github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/model"
)

type (
	tripCreator interface {
		Execute(ctx context.Context, in model.CreateTrip) (*trip.Trip, error)
	}

	processedCommands interface {
		Exists(ctx context.Context, commandID uuid.UUID) (bool, error)
		Register(ctx context.Context, commandID, tripID uuid.UUID) (bool, error)
	}

	txManager interface {
		Do(ctx context.Context, fn func(ctx context.Context) error) error
	}
)
