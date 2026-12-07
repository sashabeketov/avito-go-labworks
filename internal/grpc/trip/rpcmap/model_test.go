package rpcmap

import (
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

func TestProtoDomainConversion(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 1, 0, 0, 0, 123, time.UTC)
	input := model.Trip{
		ID: id, UserID: uuid.New(), DriverID: uuid.New(), StartedAt: now,
		StartPoint: vobject.Coordinates{Latitude: 30, Longitude: -40}, Price: 123,
		Status: vobject.TripStatusActive,
	}
	message := Trip(input)
	require.Equal(t, input.UserID.String(), message.GetUserId())
	require.Equal(t, input.DriverID.String(), message.GetDriverId())
	require.Equal(t, int64(input.Price), message.GetPrice())
	require.Equal(t, tripv1.TripStatus_TRIP_STATUS_ACTIVE, message.GetStatus())
	require.Nil(t, message.GetFinishedAt())
	require.Nil(t, message.GetLastPositionAt())

	actualID, err := ID("trip_id", message.GetId())
	require.NoError(t, err)
	require.Equal(t, id, actualID)
	actualPoint, err := Coordinates("start_point", message.GetStartPoint())
	require.NoError(t, err)
	require.Equal(t, input.StartPoint, actualPoint)
	actualTime, err := Time("started_at", message.GetStartedAt())
	require.NoError(t, err)
	require.Equal(t, &now, actualTime)

	zero := time.Time{}
	message = Trip(model.Trip{FinishedAt: &zero, LastPositionAt: &now, Status: vobject.TripStatusCompleted})
	require.Nil(t, message.GetStartedAt())
	require.Nil(t, message.GetFinishedAt())
	require.Equal(t, now, message.GetLastPositionAt().AsTime())
	require.Equal(t, tripv1.TripStatus_TRIP_STATUS_COMPLETED, message.GetStatus())
	require.Equal(t, tripv1.TripStatus_TRIP_STATUS_UNSPECIFIED, Trip(model.Trip{}).GetStatus())

	_, err = Coordinates("coordinates", nil)
	require.Error(t, err)
	absent, err := Time("recorded_at", nil)
	require.NoError(t, err)
	require.Nil(t, absent)
	_, err = Time("recorded_at", &timestamppb.Timestamp{Nanos: -1})
	require.Error(t, err)
	require.Nil(t, Position(model.TripPosition{}).GetRecordedAt())
	epoch, err := Time("recorded_at", &timestamppb.Timestamp{})
	require.NoError(t, err)
	epochTime := time.Unix(0, 0).UTC()
	require.Equal(t, &epochTime, epoch)
	presentZero, err := Time("to", timestamppb.New(time.Time{}))
	require.NoError(t, err)
	require.NotNil(t, presentZero)
	require.True(t, presentZero.IsZero())
}
