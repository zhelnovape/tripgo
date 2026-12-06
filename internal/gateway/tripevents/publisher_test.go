package tripevents_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/mock/gomock"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/gateway/tripevents"
	"github.com/zhelnovape/template/internal/infra/kafka"
)

var (
	startedAt  = time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	finishedAt = time.Date(2026, 8, 24, 12, 18, 0, 0, time.UTC)
	occurredAt = time.Date(2026, 8, 24, 12, 18, 1, 0, time.UTC)
)

type deps struct {
	publisher *Mockpublisher
	clock     *Mockclock
	reader    *sdkmetric.ManualReader
}

func newPublisher(t *testing.T) (*tripevents.Publisher, deps) {
	t.Helper()

	ctrl := gomock.NewController(t)
	d := deps{
		publisher: NewMockpublisher(ctrl),
		clock:     NewMockclock(ctrl),
		reader:    sdkmetric.NewManualReader(),
	}

	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(d.reader)).Meter("test")
	p, err := tripevents.New(d.publisher, "trip.events.v1", d.clock, meter)
	require.NoError(t, err)
	return p, d
}

func completedTrip(t *testing.T) *domain.Trip {
	t.Helper()

	tr, err := domain.New(
		uuid.New(),
		uuid.New(),
		domain.Point{Latitude: 56.8389, Longitude: 60.6057},
		domain.Point{Latitude: 56.7431, Longitude: 60.8027},
		1450,
		startedAt,
	)
	require.NoError(t, err)
	require.NoError(t, tr.Finish(finishedAt))
	return tr
}

func (d deps) published(t *testing.T) map[string]int64 {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, d.reader.Collect(context.Background(), &rm))

	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			require.Equal(t, "tripgo.events.published", m.Name)
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				eventType, _ := dp.Attributes.Value("event_type")
				result, _ := dp.Attributes.Value("result")
				got[eventType.AsString()+"/"+result.AsString()] += dp.Value
			}
		}
	}
	return got
}

func headers(msg kafka.Message) map[string]string {
	out := make(map[string]string, len(msg.Headers))
	for _, h := range msg.Headers {
		out[h.Key] = string(h.Value)
	}
	return out
}

func TestPublisher_PublishTripCompleted(t *testing.T) {
	t.Parallel()

	p, d := newPublisher(t)
	tr := completedTrip(t)

	var sent kafka.Message
	d.clock.EXPECT().Now().Return(occurredAt)
	d.publisher.EXPECT().Publish(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, msg kafka.Message) error {
			sent = msg
			return nil
		})

	require.NoError(t, p.PublishTripCompleted(context.Background(), tr))

	assert.Equal(t, "trip.events.v1", sent.Topic)
	assert.Equal(t, tr.ID.String(), string(sent.Key))

	var body map[string]any
	require.NoError(t, json.Unmarshal(sent.Value, &body))
	assert.Equal(t, "trip.completed", body["event_type"])
	assert.Equal(t, tr.ID.String(), body["trip_id"])
	assert.Equal(t, tr.UserID.String(), body["user_id"])
	assert.Equal(t, tr.DriverID.String(), body["driver_id"])
	assert.InDelta(t, 1450, body["price"], 0)
	assert.Equal(t, "2026-08-24T12:00:00Z", body["started_at"])
	assert.Equal(t, "2026-08-24T12:18:00Z", body["finished_at"])
	assert.Equal(t, "2026-08-24T12:18:01Z", body["occurred_at"])

	h := headers(sent)
	assert.Equal(t, "trip.completed", h["event_type"])
	assert.Equal(t, "application/json", h["content-type"])
	eventID, err := uuid.Parse(h["event_id"])
	require.NoError(t, err)
	assert.Equal(t, eventID.String(), body["event_id"])

	assert.Equal(t, map[string]int64{"trip.completed/ok": 1}, d.published(t))
}

func TestPublisher_GeneratesNewEventIDPerEvent(t *testing.T) {
	t.Parallel()

	p, d := newPublisher(t)
	tr := completedTrip(t)

	var ids []string
	d.clock.EXPECT().Now().Return(occurredAt).Times(2)
	d.publisher.EXPECT().Publish(gomock.Any(), gomock.Any()).Times(2).
		DoAndReturn(func(_ context.Context, msg kafka.Message) error {
			ids = append(ids, headers(msg)["event_id"])
			return nil
		})

	require.NoError(t, p.PublishTripCompleted(context.Background(), tr))
	require.NoError(t, p.PublishTripCompleted(context.Background(), tr))

	require.Len(t, ids, 2)
	assert.NotEqual(t, ids[0], ids[1])
}

func TestPublisher_PublishError(t *testing.T) {
	t.Parallel()

	p, d := newPublisher(t)
	brokerErr := errors.New("broker is down")
	d.clock.EXPECT().Now().Return(occurredAt)
	d.publisher.EXPECT().Publish(gomock.Any(), gomock.Any()).Return(brokerErr)

	err := p.PublishTripCompleted(context.Background(), completedTrip(t))

	require.ErrorIs(t, err, brokerErr)
	assert.Equal(t, map[string]int64{"trip.completed/error": 1}, d.published(t))
}

func TestPublisher_TripWithoutFinishTime(t *testing.T) {
	t.Parallel()

	p, d := newPublisher(t)
	active := completedTrip(t)
	active.FinishedAt = nil

	err := p.PublishTripCompleted(context.Background(), active)

	require.Error(t, err)
	assert.Equal(t, map[string]int64{"trip.completed/error": 1}, d.published(t))
}
