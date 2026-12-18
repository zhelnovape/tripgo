//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=${GOFILE} -destination=mocks_test.go -package=${GOPACKAGE}_test
package listpositions

import (
	"context"

	"github.com/google/uuid"

	domain "github.com/zhelnovape/template/internal/domain/trip"
)

type positionLister interface {
	Execute(ctx context.Context, tripID uuid.UUID) ([]domain.Position, error)
}
