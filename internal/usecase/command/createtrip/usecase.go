package createtrip

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhelnovape/template/internal/model"
)

type Result int

const (
	ResultCreated Result = iota + 1
	ResultDuplicate
)

var errConcurrentDuplicate = errors.New("command was registered by a concurrent delivery")

type UseCase struct {
	trips     tripCreator
	processed processedCommands
	txManager txManager
}

func New(trips tripCreator, processed processedCommands, txManager txManager) *UseCase {
	return &UseCase{trips: trips, processed: processed, txManager: txManager}
}

func (u *UseCase) Execute(ctx context.Context, cmd model.CreateTripCommand) (Result, error) {
	result := ResultCreated

	err := u.txManager.Do(ctx, func(ctx context.Context) error {
		done, err := u.processed.Exists(ctx, cmd.CommandID)
		if err != nil {
			return fmt.Errorf("check processed command: %w", err)
		}
		if done {
			result = ResultDuplicate
			return nil
		}

		t, err := u.trips.Execute(ctx, cmd.Trip)
		if err != nil {
			return fmt.Errorf("create trip: %w", err)
		}

		registered, err := u.processed.Register(ctx, cmd.CommandID, t.ID)
		if err != nil {
			return fmt.Errorf("register processed command: %w", err)
		}
		if !registered {
			return errConcurrentDuplicate
		}
		return nil
	})

	switch {
	case errors.Is(err, errConcurrentDuplicate):
		return ResultDuplicate, nil
	case err != nil:
		return 0, err
	default:
		return result, nil
	}
}
