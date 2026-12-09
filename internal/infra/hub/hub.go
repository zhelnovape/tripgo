package hub

import (
	"errors"
	"sync"

	"github.com/google/uuid"

	"github.com/zhelnovape/template/internal/domain/trip"
)

var (
	ErrSlowSubscriber = errors.New("subscriber buffer is full")
	ErrClosed         = errors.New("hub is closed")
)

type Hub struct {
	mu     sync.Mutex
	subs   map[uuid.UUID]map[*Subscription]struct{}
	buffer int
	closed bool
}

type Subscription struct {
	hub    *Hub
	tripID uuid.UUID
	ch     chan *trip.Position
	err    error
}

func New(buffer int) *Hub {
	return &Hub{
		subs:   make(map[uuid.UUID]map[*Subscription]struct{}),
		buffer: max(buffer, 1),
	}
}

func (h *Hub) Subscribe(tripID uuid.UUID) (*Subscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return nil, ErrClosed
	}

	s := &Subscription{
		hub:    h,
		tripID: tripID,
		ch:     make(chan *trip.Position, h.buffer),
	}
	if h.subs[tripID] == nil {
		h.subs[tripID] = make(map[*Subscription]struct{})
	}
	h.subs[tripID][s] = struct{}{}
	return s, nil
}

func (h *Hub) Publish(p *trip.Position) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for s := range h.subs[p.TripID] {
		select {
		case s.ch <- p:
		default:
			h.drop(s, ErrSlowSubscriber)
		}
	}
}

func (h *Hub) CloseTrip(tripID uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for s := range h.subs[tripID] {
		h.drop(s, nil)
	}
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.closed = true
	for _, group := range h.subs {
		for s := range group {
			h.drop(s, ErrClosed)
		}
	}
}

func (h *Hub) Subscribers(tripID uuid.UUID) int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return len(h.subs[tripID])
}

func (h *Hub) drop(s *Subscription, err error) {
	group, ok := h.subs[s.tripID]
	if !ok {
		return
	}
	if _, ok := group[s]; !ok {
		return
	}

	delete(group, s)
	if len(group) == 0 {
		delete(h.subs, s.tripID)
	}
	s.err = err
	close(s.ch)
}

func (s *Subscription) Positions() <-chan *trip.Position {
	return s.ch
}

func (s *Subscription) Err() error {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()

	return s.err
}

func (s *Subscription) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()

	s.hub.drop(s, nil)
}
