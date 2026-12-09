package trip

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	tripv1 "github.com/zhelnovape/template/internal/generated/trip/v1"
)

func TripToProto(t *domain.Trip) *tripv1.Trip {
	if t == nil {
		return nil
	}

	return &tripv1.Trip{
		Id:             t.ID.String(),
		UserId:         t.UserID.String(),
		DriverId:       t.DriverID.String(),
		StartPoint:     PointToProto(t.Start),
		EndPoint:       PointToProto(t.End),
		Price:          t.Price,
		Status:         StatusToProto(t.Status),
		StartedAt:      TimeToProto(t.StartedAt),
		FinishedAt:     TimePtrToProto(t.FinishedAt),
		LastPositionAt: TimePtrToProto(t.LastPositionAt),
	}
}

func PositionToProto(p *domain.Position) *tripv1.Position {
	if p == nil {
		return nil
	}

	return &tripv1.Position{
		Id:          p.ID,
		TripId:      p.TripID.String(),
		Coordinates: PointToProto(p.Point),
		RecordedAt:  TimeToProto(p.RecordedAt),
	}
}

func PositionsToProto(positions []domain.Position) []*tripv1.Position {
	out := make([]*tripv1.Position, 0, len(positions))
	for i := range positions {
		out = append(out, PositionToProto(&positions[i]))
	}
	return out
}

func StatusToProto(s domain.Status) tripv1.TripStatus {
	switch s {
	case domain.StatusActive:
		return tripv1.TripStatus_TRIP_STATUS_ACTIVE
	case domain.StatusCompleted:
		return tripv1.TripStatus_TRIP_STATUS_COMPLETED
	default:
		return tripv1.TripStatus_TRIP_STATUS_UNSPECIFIED
	}
}

func PointToProto(p domain.Point) *tripv1.Coordinates {
	return &tripv1.Coordinates{Latitude: p.Latitude, Longitude: p.Longitude}
}

func PointFromProto(field string, c *tripv1.Coordinates) (domain.Point, error) {
	if c == nil {
		return domain.Point{}, &domain.ValidationError{Field: field, Reason: "is required"}
	}
	return domain.Point{Latitude: c.GetLatitude(), Longitude: c.GetLongitude()}, nil
}

func TimeToProto(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func TimePtrToProto(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return TimeToProto(*t)
}

func TimeFromProto(field string, ts *timestamppb.Timestamp) (time.Time, error) {
	if ts == nil {
		return time.Time{}, nil
	}
	if err := ts.CheckValid(); err != nil {
		return time.Time{}, &domain.ValidationError{Field: field, Reason: "must be a valid timestamp"}
	}
	return ts.AsTime(), nil
}
