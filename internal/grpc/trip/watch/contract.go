//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=${GOFILE} -destination=mocks_test.go -package=${GOPACKAGE}_test
package watch

import (
	"context"

	"github.com/google/uuid"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/infra/hub"
)

type (
	tripGetter interface {
		Execute(ctx context.Context, id uuid.UUID) (*domain.Trip, error)
	}

	subscriber interface {
		Subscribe(tripID uuid.UUID) (*hub.Subscription, error)
	}
)
