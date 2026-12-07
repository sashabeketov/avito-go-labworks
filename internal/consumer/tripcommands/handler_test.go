package tripcommands

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
)

func TestHandleCommand(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		ctrl := gomock.NewController(t)
		trips := NewMocktripCreator(ctrl)
		inbox := NewMockcommandRepository(ctrl)
		ctx := t.Context()
		commandID, tripID, userID, driverID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		payload, err := json.Marshal(map[string]any{
			"command_id": commandID, "user_id": userID, "driver_id": driverID, "price": 0,
			"start_point": map[string]float64{"latitude": 0, "longitude": 0},
			"end_point":   map[string]float64{"latitude": 1, "longitude": 2},
			"issued_at":   time.Now().UTC(), "new_optional_field": true,
		})
		require.NoError(t, err)

		input := createuc.Input{UserID: userID, DriverID: driverID, EndPoint: vobject.Coordinates{Latitude: 1, Longitude: 2}}
		trips.EXPECT().ExecuteCommand(ctx, input, gomock.Any()).DoAndReturn(
			func(ctx context.Context, _ createuc.Input, reserve func(context.Context, uuid.UUID) (bool, error)) (bool, error) {
				inserted, err := reserve(ctx, tripID)
				return !inserted, err
			})
		inbox.EXPECT().Register(ctx, commandID, tripID).Return(!duplicate, nil)

		result, err := New(trips, inbox).Handle(ctx, []byte(driverID.String()), payload)
		require.NoError(t, err)
		require.Equal(t, duplicate, result)
	}
}

func TestMalformedCommandIsRejectedBeforeUseCase(t *testing.T) {
	ctrl := gomock.NewController(t)
	handler := New(NewMocktripCreator(ctrl), NewMockcommandRepository(ctrl))

	for _, invalid := range []string{
		`{}`, `null`, `{"command_id": invalid}`, `{"price": "123"}`, `{} {}`,
		`{"command_id":"3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c73","price":0,"issued_at":"2026-08-24T12:00:00Z","start_point":{"latitude":null,"longitude":0},"end_point":{"latitude":0,"longitude":0}}`,
	} {
		_, err := handler.Handle(t.Context(), nil, []byte(invalid))
		require.ErrorIs(t, err, ErrInvalidCommand)
	}
}

func TestCommandRejectsMissingOrWrongKafkaKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	handler := New(NewMocktripCreator(ctrl), NewMockcommandRepository(ctrl))
	payload := []byte(`{
		"command_id": "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c73",
		"user_id": "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c72",
		"driver_id": "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c71",
		"price": 0,
		"issued_at": "2026-08-24T12:00:00Z",
		"start_point": {"latitude": 0, "longitude": 0},
		"end_point": {"latitude": 0, "longitude": 0}
	}`)
	for _, key := range [][]byte{nil, []byte(uuid.New().String())} {
		_, err := handler.Handle(t.Context(), key, payload)
		require.ErrorIs(t, err, ErrInvalidCommand)
		require.ErrorContains(t, err, "Kafka key must equal")
	}
}
