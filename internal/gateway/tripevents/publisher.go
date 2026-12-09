package tripevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/infra/kafka"
)

const (
	EventTypeTripCompleted = "trip.completed"

	resultOK    = "ok"
	resultError = "error"
)

type TripCompletedEvent struct {
	EventID    uuid.UUID `json:"event_id"`
	EventType  string    `json:"event_type"`
	TripID     uuid.UUID `json:"trip_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	Price      int64     `json:"price"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OccurredAt time.Time `json:"occurred_at"`
}

type Publisher struct {
	publisher publisher
	topic     string
	clock     clock
	published metric.Int64Counter
}

func New(pub publisher, topic string, clk clock, meter metric.Meter) (*Publisher, error) {
	published, err := meter.Int64Counter("tripgo.events.published",
		metric.WithUnit("{event}"),
		metric.WithDescription("Number of published events by result."),
	)
	if err != nil {
		return nil, fmt.Errorf("create events published counter: %w", err)
	}

	return &Publisher{publisher: pub, topic: topic, clock: clk, published: published}, nil
}

func (p *Publisher) PublishTripCompleted(ctx context.Context, t *domain.Trip) error {
	msg, err := p.buildMessage(t)
	if err != nil {
		p.count(ctx, resultError)
		return err
	}

	if err := p.publisher.Publish(ctx, msg); err != nil {
		p.count(ctx, resultError)
		return err
	}

	p.count(ctx, resultOK)
	return nil
}

func (p *Publisher) buildMessage(t *domain.Trip) (kafka.Message, error) {
	if t.FinishedAt == nil {
		return kafka.Message{}, errors.New("build trip completed event: trip has no finish time")
	}

	event := TripCompletedEvent{
		EventID:    uuid.New(),
		EventType:  EventTypeTripCompleted,
		TripID:     t.ID,
		UserID:     t.UserID,
		DriverID:   t.DriverID,
		Price:      t.Price,
		StartedAt:  t.StartedAt.UTC(),
		FinishedAt: t.FinishedAt.UTC(),
		OccurredAt: p.clock.Now().UTC(),
	}

	body, err := json.Marshal(event)
	if err != nil {
		return kafka.Message{}, fmt.Errorf("encode trip completed event: %w", err)
	}

	return kafka.Message{
		Topic: p.topic,
		Key:   []byte(t.ID.String()),
		Value: body,
		Headers: []kafka.Header{
			{Key: "event_type", Value: []byte(event.EventType)},
			{Key: "event_id", Value: []byte(event.EventID.String())},
			{Key: "content-type", Value: []byte("application/json")},
		},
	}, nil
}

func (p *Publisher) count(ctx context.Context, result string) {
	p.published.Add(ctx, 1, metric.WithAttributes(
		attribute.String("event_type", EventTypeTripCompleted),
		attribute.String("result", result),
	))
}
