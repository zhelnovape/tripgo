package createtrip_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/model"
	"github.com/zhelnovape/template/internal/usecase/command/createtrip"
)

type deps struct {
	trips     *MocktripCreator
	processed *MockprocessedCommands
	txManager *MocktxManager
}

func newUseCase(t *testing.T) (*createtrip.UseCase, deps) {
	t.Helper()

	ctrl := gomock.NewController(t)
	d := deps{
		trips:     NewMocktripCreator(ctrl),
		processed: NewMockprocessedCommands(ctrl),
		txManager: NewMocktxManager(ctrl),
	}
	d.txManager.EXPECT().
		Do(gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, fn func(ctx context.Context) error) error {
			return fn(ctx)
		})

	return createtrip.New(d.trips, d.processed, d.txManager), d
}

func newCommand() model.CreateTripCommand {
	return model.CreateTripCommand{
		CommandID: uuid.New(),
		Trip: model.CreateTrip{
			UserID:   uuid.New(),
			DriverID: uuid.New(),
			Start:    trip.Point{Latitude: 56.8389, Longitude: 60.6057},
			End:      trip.Point{Latitude: 56.7431, Longitude: 60.8027},
			Price:    1450,
		},
	}
}

func newTrip(t *testing.T, cmd model.CreateTripCommand) *trip.Trip {
	t.Helper()

	tr, err := trip.New(cmd.Trip.UserID, cmd.Trip.DriverID, cmd.Trip.Start, cmd.Trip.End, cmd.Trip.Price, time.Now().UTC())
	require.NoError(t, err)
	return tr
}

func TestUseCase_Execute_Created(t *testing.T) {
	t.Parallel()

	uc, d := newUseCase(t)
	cmd := newCommand()
	created := newTrip(t, cmd)

	gomock.InOrder(
		d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(false, nil),
		d.trips.EXPECT().Execute(gomock.Any(), cmd.Trip).Return(created, nil),
		d.processed.EXPECT().Register(gomock.Any(), cmd.CommandID, created.ID).Return(true, nil),
	)

	result, err := uc.Execute(context.Background(), cmd)

	require.NoError(t, err)
	assert.Equal(t, createtrip.ResultCreated, result)
}

func TestUseCase_Execute_DuplicateDoesNotCreateTrip(t *testing.T) {
	t.Parallel()

	uc, d := newUseCase(t)
	cmd := newCommand()
	d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(true, nil)

	result, err := uc.Execute(context.Background(), cmd)

	require.NoError(t, err)
	assert.Equal(t, createtrip.ResultDuplicate, result)
}

func TestUseCase_Execute_ConcurrentDuplicateIsRolledBack(t *testing.T) {
	t.Parallel()

	uc, d := newUseCase(t)
	cmd := newCommand()
	created := newTrip(t, cmd)

	d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(false, nil)
	d.trips.EXPECT().Execute(gomock.Any(), cmd.Trip).Return(created, nil)
	d.processed.EXPECT().Register(gomock.Any(), cmd.CommandID, created.ID).Return(false, nil)

	result, err := uc.Execute(context.Background(), cmd)

	require.NoError(t, err)
	assert.Equal(t, createtrip.ResultDuplicate, result)
}

func TestUseCase_Execute_Errors(t *testing.T) {
	t.Parallel()

	dbErr := errors.New("connection refused")

	tests := []struct {
		name  string
		setup func(d deps, cmd model.CreateTripCommand)
		want  error
	}{
		{
			name: "check fails",
			setup: func(d deps, cmd model.CreateTripCommand) {
				d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(false, dbErr)
			},
			want: dbErr,
		},
		{
			name: "driver busy",
			setup: func(d deps, cmd model.CreateTripCommand) {
				d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(false, nil)
				d.trips.EXPECT().Execute(gomock.Any(), cmd.Trip).Return(nil, trip.ErrDriverBusy)
			},
			want: trip.ErrDriverBusy,
		},
		{
			name: "validation",
			setup: func(d deps, cmd model.CreateTripCommand) {
				d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(false, nil)
				d.trips.EXPECT().Execute(gomock.Any(), cmd.Trip).Return(nil, &trip.ValidationError{Field: "price", Reason: "x"})
			},
			want: &trip.ValidationError{},
		},
		{
			name: "register fails",
			setup: func(d deps, cmd model.CreateTripCommand) {
				d.processed.EXPECT().Exists(gomock.Any(), cmd.CommandID).Return(false, nil)
				d.trips.EXPECT().Execute(gomock.Any(), cmd.Trip).Return(newTrip(t, cmd), nil)
				d.processed.EXPECT().Register(gomock.Any(), cmd.CommandID, gomock.Any()).Return(false, dbErr)
			},
			want: dbErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			uc, d := newUseCase(t)
			cmd := newCommand()
			tt.setup(d, cmd)

			_, err := uc.Execute(context.Background(), cmd)

			require.Error(t, err)
			var validationErr *trip.ValidationError
			if errors.As(tt.want, &validationErr) {
				assert.ErrorAs(t, err, &validationErr)
				return
			}
			assert.ErrorIs(t, err, tt.want)
		})
	}
}
