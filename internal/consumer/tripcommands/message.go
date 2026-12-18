package tripcommands

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/model"
)

type DecodeError struct {
	Err error
}

func (e *DecodeError) Error() string {
	return "decode create trip command: " + e.Err.Error()
}

func (e *DecodeError) Unwrap() error {
	return e.Err
}

type coordinates struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type createTripMessage struct {
	CommandID  *uuid.UUID   `json:"command_id"`
	UserID     *uuid.UUID   `json:"user_id"`
	DriverID   *uuid.UUID   `json:"driver_id"`
	StartPoint *coordinates `json:"start_point"`
	EndPoint   *coordinates `json:"end_point"`
	Price      *int64       `json:"price"`
	IssuedAt   *time.Time   `json:"issued_at"`
}

func decode(value []byte) (model.CreateTripCommand, error) {
	var msg createTripMessage

	dec := json.NewDecoder(bytes.NewReader(value))
	if err := dec.Decode(&msg); err != nil {
		return model.CreateTripCommand{}, &DecodeError{Err: err}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return model.CreateTripCommand{}, &DecodeError{Err: errors.New("unexpected data after the JSON object")}
	}

	if err := msg.validate(); err != nil {
		return model.CreateTripCommand{}, err
	}

	return model.CreateTripCommand{
		CommandID: *msg.CommandID,
		Trip: model.CreateTrip{
			UserID:   *msg.UserID,
			DriverID: *msg.DriverID,
			Start:    domain.Point{Latitude: *msg.StartPoint.Latitude, Longitude: *msg.StartPoint.Longitude},
			End:      domain.Point{Latitude: *msg.EndPoint.Latitude, Longitude: *msg.EndPoint.Longitude},
			Price:    *msg.Price,
		},
	}, nil
}

func (m createTripMessage) validate() error {
	switch {
	case m.CommandID == nil:
		return missing("command_id")
	case *m.CommandID == uuid.Nil:
		return &domain.ValidationError{Field: "command_id", Reason: "must not be empty"}
	case m.UserID == nil:
		return missing("user_id")
	case m.DriverID == nil:
		return missing("driver_id")
	case m.Price == nil:
		return missing("price")
	case m.IssuedAt == nil:
		return missing("issued_at")
	}

	if err := m.StartPoint.validate("start_point"); err != nil {
		return err
	}
	return m.EndPoint.validate("end_point")
}

func (c *coordinates) validate(name string) error {
	switch {
	case c == nil:
		return missing(name)
	case c.Latitude == nil:
		return missing(name + ".latitude")
	case c.Longitude == nil:
		return missing(name + ".longitude")
	}
	return nil
}

func missing(field string) error {
	return &domain.ValidationError{Field: field, Reason: "is required"}
}
