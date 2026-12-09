//go:build integration

package command_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	commandrepo "github.com/zhelnovape/template/internal/repository/command"
	triprepo "github.com/zhelnovape/template/internal/repository/trip"
)

const queryTimeout = 3 * time.Second

func openPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		databaseURL = os.Getenv("DATABASE_URL")
	}
	require.NotEmpty(t, databaseURL, "set TEST_DATABASE_URL or DATABASE_URL")

	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	require.NoError(t, pool.Ping(context.Background()))
	t.Cleanup(pool.Close)
	return pool
}

func saveTrip(t *testing.T, pool *pgxpool.Pool) *domain.Trip {
	t.Helper()

	tr, err := domain.New(
		uuid.New(),
		uuid.New(),
		domain.Point{Latitude: 56.8389, Longitude: 60.6057},
		domain.Point{Latitude: 56.7431, Longitude: 60.8027},
		1450,
		time.Now().UTC().Truncate(time.Microsecond),
	)
	require.NoError(t, err)
	require.NoError(t, triprepo.New(pool, queryTimeout).Save(context.Background(), tr))

	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DELETE FROM trips WHERE id = $1", tr.ID)
		require.NoError(t, err)
	})
	return tr
}

func TestRepository_ExistsAndRegister(t *testing.T) {
	pool := openPool(t)
	repo := commandrepo.New(pool, queryTimeout)
	ctx := context.Background()
	tr := saveTrip(t, pool)
	commandID := uuid.New()

	exists, err := repo.Exists(ctx, commandID)
	require.NoError(t, err)
	require.False(t, exists)

	registered, err := repo.Register(ctx, commandID, tr.ID)
	require.NoError(t, err)
	require.True(t, registered)

	exists, err = repo.Exists(ctx, commandID)
	require.NoError(t, err)
	require.True(t, exists)

	registered, err = repo.Register(ctx, commandID, tr.ID)
	require.NoError(t, err)
	require.False(t, registered)
}

func TestRepository_RegisterUnknownTrip(t *testing.T) {
	repo := commandrepo.New(openPool(t), queryTimeout)

	_, err := repo.Register(context.Background(), uuid.New(), uuid.New())

	require.Error(t, err)
}
