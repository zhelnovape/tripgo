package hub_test

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/infra/hub"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func position(tripID uuid.UUID, id int64) *trip.Position {
	return &trip.Position{ID: id, TripID: tripID, RecordedAt: time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)}
}

func subscribe(t *testing.T, h *hub.Hub, tripID uuid.UUID) *hub.Subscription {
	t.Helper()

	s, err := h.Subscribe(tripID)
	require.NoError(t, err)
	return s
}

func TestHub_AllSubscribersOfTripReceivePosition(t *testing.T) {
	h := hub.New(4)
	tripID := uuid.New()
	first, second := subscribe(t, h, tripID), subscribe(t, h, tripID)
	other := subscribe(t, h, uuid.New())

	h.Publish(position(tripID, 1))

	assert.EqualValues(t, 1, (<-first.Positions()).ID)
	assert.EqualValues(t, 1, (<-second.Positions()).ID)
	assert.Empty(t, other.Positions())
}

func TestHub_PreservesOrder(t *testing.T) {
	h := hub.New(8)
	tripID := uuid.New()
	s := subscribe(t, h, tripID)

	for i := int64(1); i <= 5; i++ {
		h.Publish(position(tripID, i))
	}

	for i := int64(1); i <= 5; i++ {
		assert.Equal(t, i, (<-s.Positions()).ID)
	}
}

func TestHub_PublishWithoutSubscribersIsNoop(t *testing.T) {
	h := hub.New(1)

	assert.NotPanics(t, func() { h.Publish(position(uuid.New(), 1)) })
}

func TestHub_SlowSubscriberIsClosedAndOthersKeepReceiving(t *testing.T) {
	h := hub.New(2)
	tripID := uuid.New()
	slow, fast := subscribe(t, h, tripID), subscribe(t, h, tripID)

	for i := int64(1); i <= 3; i++ {
		h.Publish(position(tripID, i))
		assert.Equal(t, i, (<-fast.Positions()).ID)
	}

	assert.Equal(t, 1, h.Subscribers(tripID))
	assert.EqualValues(t, 1, (<-slow.Positions()).ID)
	assert.EqualValues(t, 2, (<-slow.Positions()).ID)
	_, open := <-slow.Positions()
	assert.False(t, open)
	assert.ErrorIs(t, slow.Err(), hub.ErrSlowSubscriber)

	h.Publish(position(tripID, 4))
	assert.EqualValues(t, 4, (<-fast.Positions()).ID)
	assert.NoError(t, fast.Err())
}

func TestHub_PublishDoesNotBlockOnSlowSubscriber(t *testing.T) {
	h := hub.New(1)
	tripID := uuid.New()
	subscribe(t, h, tripID)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := int64(0); i < 1000; i++ {
			h.Publish(position(tripID, i))
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publish blocked on a slow subscriber")
	}
}

func TestHub_CloseTripClosesOnlyThatTrip(t *testing.T) {
	h := hub.New(1)
	tripID, otherID := uuid.New(), uuid.New()
	first, second := subscribe(t, h, tripID), subscribe(t, h, tripID)
	subscribe(t, h, otherID)

	h.CloseTrip(tripID)

	for _, s := range []*hub.Subscription{first, second} {
		_, open := <-s.Positions()
		assert.False(t, open)
		assert.NoError(t, s.Err())
	}
	assert.Zero(t, h.Subscribers(tripID))
	assert.Equal(t, 1, h.Subscribers(otherID))
}

func TestHub_CloseClosesAllAndRejectsNewSubscribers(t *testing.T) {
	h := hub.New(1)
	s := subscribe(t, h, uuid.New())

	h.Close()

	_, open := <-s.Positions()
	assert.False(t, open)
	assert.ErrorIs(t, s.Err(), hub.ErrClosed)

	_, err := h.Subscribe(uuid.New())
	assert.ErrorIs(t, err, hub.ErrClosed)
}

func TestSubscription_CloseUnsubscribesAndIsIdempotent(t *testing.T) {
	h := hub.New(1)
	tripID := uuid.New()
	s := subscribe(t, h, tripID)

	s.Close()
	s.Close()

	_, open := <-s.Positions()
	assert.False(t, open)
	assert.Zero(t, h.Subscribers(tripID))
	assert.NotPanics(t, func() { h.Publish(position(tripID, 1)) })
}

func TestHub_ConcurrentUse(t *testing.T) {
	h := hub.New(4)
	tripID := uuid.New()

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				s, err := h.Subscribe(tripID)
				if err != nil {
					return
				}
				select {
				case <-s.Positions():
				default:
				}
				s.Close()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := int64(0); i < 500; i++ {
			h.Publish(position(tripID, i))
		}
		h.CloseTrip(tripID)
	}()
	wg.Wait()

	h.Close()
	assert.Zero(t, h.Subscribers(tripID))
}
