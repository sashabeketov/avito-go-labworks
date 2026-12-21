package rpcmap

import (
	"time"
	"uuid"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

func ID(field, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil() {
		return uuid.Nil(), &trip.ValidationError{Field: field, Reason: "must be a non-zero UUID", Cause: err}
	}
	return id, nil
}

func Coordinates(field string, value *tripv1.Coordinates) (vobject.Coordinates, error) {
	if value == nil {
		return vobject.Coordinates{}, &trip.ValidationError{Field: field, Reason: "must be provided"}
	}
	return vobject.Coordinates{Latitude: value.GetLatitude(), Longitude: value.GetLongitude()}, nil
}

func Time(field string, value *timestamppb.Timestamp) (*time.Time, error) {
	if value == nil {
		return nil, nil
	}
	if err := value.CheckValid(); err != nil {
		return nil, &trip.ValidationError{Field: field, Reason: "must be a valid timestamp", Cause: err}
	}
	parsed := value.AsTime()
	return &parsed, nil
}

func Trip(value model.Trip) *tripv1.Trip {
	return &tripv1.Trip{
		Id: value.ID.String(), UserId: value.UserID.String(), DriverId: value.DriverID.String(),
		StartPoint: coordinates(value.StartPoint), EndPoint: coordinates(value.EndPoint),
		Price: int64(value.Price), Status: tripStatus(value.Status), StartedAt: timestamp(value.StartedAt),
		FinishedAt: optionalTimestamp(value.FinishedAt), LastPositionAt: optionalTimestamp(value.LastPositionAt),
	}
}

func Position(value model.TripPosition) *tripv1.Position {
	return &tripv1.Position{
		Id: value.ID, TripId: value.TripID.String(), Coordinates: coordinates(value.Coordinates),
		RecordedAt: timestamp(value.RecordedAt),
	}
}

func coordinates(value vobject.Coordinates) *tripv1.Coordinates {
	return &tripv1.Coordinates{Latitude: value.Latitude, Longitude: value.Longitude}
}

func timestamp(value time.Time) *timestamppb.Timestamp {
	if value.IsZero() {
		return nil
	}
	return timestamppb.New(value)
}

func optionalTimestamp(value *time.Time) *timestamppb.Timestamp {
	if value == nil {
		return nil
	}
	return timestamp(*value)
}

func tripStatus(value vobject.TripStatus) tripv1.TripStatus {
	switch value {
	case vobject.TripStatusActive:
		return tripv1.TripStatus_TRIP_STATUS_ACTIVE
	case vobject.TripStatusCompleted:
		return tripv1.TripStatus_TRIP_STATUS_COMPLETED
	default:
		return tripv1.TripStatus_TRIP_STATUS_UNSPECIFIED
	}
}
