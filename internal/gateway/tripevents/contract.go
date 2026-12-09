//go:generate go run go.uber.org/mock/mockgen@v0.6.0 -source=${GOFILE} -destination=mocks_test.go -package=${GOPACKAGE}_test
package tripevents

import (
	"context"
	"time"

	"github.com/zhelnovape/template/internal/infra/kafka"
)

type (
	publisher interface {
		Publish(ctx context.Context, msg kafka.Message) error
	}

	clock interface {
		Now() time.Time
	}
)
