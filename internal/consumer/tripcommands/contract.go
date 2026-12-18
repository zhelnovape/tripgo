//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=${GOFILE} -destination=mocks_test.go -package=${GOPACKAGE}_test
package tripcommands

import (
	"context"
	"time"

	"github.com/zhelnovape/template/internal/infra/kafka"
	"github.com/zhelnovape/template/internal/model"
	"github.com/zhelnovape/template/internal/usecase/command/createtrip"
)

type (
	createTripCommand interface {
		Execute(ctx context.Context, cmd model.CreateTripCommand) (createtrip.Result, error)
	}

	dlqPublisher interface {
		Publish(ctx context.Context, msg kafka.Message) error
	}

	clock interface {
		Now() time.Time
	}
)
