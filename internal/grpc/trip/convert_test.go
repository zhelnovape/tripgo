package trip_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
	tripgrpc "github.com/zhelnovape/template/internal/grpc/trip"
)

func TestTripToProto(t *testing.T) {
	t.Parallel()

	finishedAt := time.Date(2026, 8, 24, 12, 18, 0, 0, time.UTC)
	lastPositionAt := time.Date(2026, 8, 24, 12, 10, 0, 0, time.UTC)
	src := &domain.Trip{
		ID:             uuid.New(),
		UserID:         uuid.New(),
		DriverID:       uuid.New(),
		Start:          domain.Point{Latitude: 1, Longitude: 2},
		End:            domain.Point{Latitude: 3, Longitude: 4},
		Price:          1450,
		Status:         domain.StatusCompleted,
		StartedAt:      time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC),
		FinishedAt:     &finishedAt,
		LastPositionAt: &lastPositionAt,
	}

	got := tripgrpc.TripToProto(src)

	assert.Equal(t, src.ID.String(), got.GetId())
	assert.Equal(t, src.UserID.String(), got.GetUserId())
	assert.Equal(t, src.DriverID.String(), got.GetDriverId())
	assert.InDelta(t, 1, got.GetStartPoint().GetLatitude(), 0)
	assert.InDelta(t, 4, got.GetEndPoint().GetLongitude(), 0)
	assert.Equal(t, int64(1450), got.GetPrice())
	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_COMPLETED, got.GetStatus())
	assert.True(t, src.StartedAt.Equal(got.GetStartedAt().AsTime()))
	assert.True(t, finishedAt.Equal(got.GetFinishedAt().AsTime()))
	assert.True(t, lastPositionAt.Equal(got.GetLastPositionAt().AsTime()))
}

func TestTripToProto_NilAndZero(t *testing.T) {
	t.Parallel()

	assert.Nil(t, tripgrpc.TripToProto(nil))

	got := tripgrpc.TripToProto(&domain.Trip{Status: domain.StatusActive})
	assert.Nil(t, got.GetStartedAt())
	assert.Nil(t, got.GetFinishedAt())
	assert.Nil(t, got.GetLastPositionAt())
	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_ACTIVE, got.GetStatus())
}

func TestStatusToProto(t *testing.T) {
	t.Parallel()

	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_ACTIVE, tripgrpc.StatusToProto(domain.StatusActive))
	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_COMPLETED, tripgrpc.StatusToProto(domain.StatusCompleted))
	assert.Equal(t, tripv1.TripStatus_TRIP_STATUS_UNSPECIFIED, tripgrpc.StatusToProto("unknown"))
}

func TestPositionToProto(t *testing.T) {
	t.Parallel()

	assert.Nil(t, tripgrpc.PositionToProto(nil))

	src := &domain.Position{
		ID:         7,
		TripID:     uuid.New(),
		Point:      domain.Point{Latitude: 56.8, Longitude: 60.6},
		RecordedAt: time.Date(2026, 8, 24, 12, 5, 0, 0, time.UTC),
	}
	got := tripgrpc.PositionToProto(src)

	assert.Equal(t, int64(7), got.GetId())
	assert.Equal(t, src.TripID.String(), got.GetTripId())
	assert.InDelta(t, 56.8, got.GetCoordinates().GetLatitude(), 0)
	assert.True(t, src.RecordedAt.Equal(got.GetRecordedAt().AsTime()))

	assert.Nil(t, tripgrpc.PositionToProto(&domain.Position{}).GetRecordedAt())
}

func TestPositionsToProto(t *testing.T) {
	t.Parallel()

	assert.Empty(t, tripgrpc.PositionsToProto(nil))
	assert.NotNil(t, tripgrpc.PositionsToProto(nil))
	assert.Len(t, tripgrpc.PositionsToProto([]domain.Position{{ID: 1}, {ID: 2}}), 2)
}

func TestPoint_RoundTrip(t *testing.T) {
	t.Parallel()

	src := domain.Point{Latitude: 59.9398, Longitude: 30.3146}

	got, err := tripgrpc.PointFromProto("start_point", tripgrpc.PointToProto(src))

	require.NoError(t, err)
	assert.Equal(t, src, got)
}

func TestPointFromProto_Nil(t *testing.T) {
	t.Parallel()

	_, err := tripgrpc.PointFromProto("start_point", nil)

	var validationErr *domain.ValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Equal(t, "start_point", validationErr.Field)
}

func TestTime_RoundTrip(t *testing.T) {
	t.Parallel()

	src := time.Date(2026, 8, 24, 12, 0, 0, 123, time.UTC)

	got, err := tripgrpc.TimeFromProto("recorded_at", tripgrpc.TimeToProto(src))

	require.NoError(t, err)
	assert.True(t, src.Equal(got))
}

func TestTime_ZeroAndNil(t *testing.T) {
	t.Parallel()

	assert.Nil(t, tripgrpc.TimeToProto(time.Time{}))
	assert.Nil(t, tripgrpc.TimePtrToProto(nil))

	got, err := tripgrpc.TimeFromProto("recorded_at", nil)
	require.NoError(t, err)
	assert.True(t, got.IsZero())
}

func TestTimeFromProto_Invalid(t *testing.T) {
	t.Parallel()

	_, err := tripgrpc.TimeFromProto("recorded_at", &timestamppb.Timestamp{Seconds: 1 << 60})

	var validationErr *domain.ValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Equal(t, "recorded_at", validationErr.Field)
}

func TestParseID(t *testing.T) {
	t.Parallel()

	id := uuid.New()
	got, err := tripgrpc.ParseID("trip_id", id.String())
	require.NoError(t, err)
	assert.Equal(t, id, got)

	_, err = tripgrpc.ParseID("trip_id", "42")
	var validationErr *domain.ValidationError
	require.ErrorAs(t, err, &validationErr)
}
