package tripcommands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
)

const validCommand = `{
	"command_id": "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c73",
	"user_id": "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c72",
	"driver_id": "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c71",
	"start_point": {"latitude": 0, "longitude": 0},
	"end_point": {"latitude": 1, "longitude": 2},
	"price": 0,
	"issued_at": "2026-08-24T12:00:00Z",
	"new_optional_field": true
}`

func TestHandleCommand(t *testing.T) {
	commandID := uuid.MustParse("3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c73")
	tripID := uuid.MustParse("3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c74")
	input := createuc.Input{
		UserID:   uuid.MustParse("3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c72"),
		DriverID: uuid.MustParse("3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c71"),
		Price:    0,
		EndPoint: vobject.Coordinates{Latitude: 1, Longitude: 2},
	}
	inboxErr := errors.New("inbox unavailable")

	tests := []struct {
		name          string
		setup         func(t *testing.T, ctrl *gomock.Controller) *Handler
		wantDuplicate bool
		wantErr       error
	}{
		{
			name: "new command creates trip and registers command",
			setup: func(t *testing.T, ctrl *gomock.Controller) *Handler {
				trips := NewMocktripCreator(ctrl)
				inbox := NewMockcommandRepository(ctrl)
				txCtx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)

				inbox.EXPECT().Register(txCtx, commandID, tripID).Return(true, nil)
				trips.EXPECT().
					ExecuteCommand(t.Context(), input, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ createuc.Input, register func(context.Context, uuid.UUID) (bool, error)) (bool, error) {
						inserted, err := register(txCtx, tripID)
						return !inserted, err
					})

				return New(trips, inbox)
			},
		},
		{
			name: "already registered command is a duplicate",
			setup: func(t *testing.T, ctrl *gomock.Controller) *Handler {
				trips := NewMocktripCreator(ctrl)
				inbox := NewMockcommandRepository(ctrl)
				txCtx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)

				inbox.EXPECT().Register(txCtx, commandID, tripID).Return(false, nil)
				trips.EXPECT().
					ExecuteCommand(t.Context(), input, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ createuc.Input, register func(context.Context, uuid.UUID) (bool, error)) (bool, error) {
						inserted, err := register(txCtx, tripID)
						return !inserted, err
					})

				return New(trips, inbox)
			},
			wantDuplicate: true,
		},
		{
			name: "inbox error is returned to consumer",
			setup: func(t *testing.T, ctrl *gomock.Controller) *Handler {
				trips := NewMocktripCreator(ctrl)
				inbox := NewMockcommandRepository(ctrl)
				txCtx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)

				inbox.EXPECT().Register(txCtx, commandID, tripID).Return(false, inboxErr)
				trips.EXPECT().
					ExecuteCommand(t.Context(), input, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ createuc.Input, register func(context.Context, uuid.UUID) (bool, error)) (bool, error) {
						_, err := register(txCtx, tripID)
						return false, err
					})

				return New(trips, inbox)
			},
			wantErr: inboxErr,
		},
		{
			name: "active trip for driver is a business conflict",
			setup: func(t *testing.T, ctrl *gomock.Controller) *Handler {
				trips := NewMocktripCreator(ctrl)
				inbox := NewMockcommandRepository(ctrl)

				trips.EXPECT().
					ExecuteCommand(t.Context(), input, gomock.Any()).
					Return(false, trip.ErrDriverHasActiveTrip)

				return New(trips, inbox)
			},
			wantErr: trip.ErrDriverHasActiveTrip,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			handler := tt.setup(t, ctrl)

			duplicate, err := handler.Handle(t.Context(), []byte(input.DriverID.String()), []byte(validCommand))

			require.ErrorIs(t, err, tt.wantErr)
			require.Equal(t, tt.wantDuplicate, duplicate)
		})
	}
}

func TestHandleRejectsMalformedCommand(t *testing.T) {
	const requiredFieldsError = "command_id, issued_at and price are required"
	const decodeError = "decode JSON"
	driverKey := "3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c71"

	tests := []struct {
		name       string
		body       string
		wantDetail string
	}{
		{
			name:       "empty object",
			body:       "{}",
			wantDetail: requiredFieldsError,
		},
		{
			name:       "null body",
			body:       "null",
			wantDetail: requiredFieldsError,
		},
		{
			name:       "broken JSON",
			body:       `{"command_id": invalid}`,
			wantDetail: decodeError,
		},
		{
			name:       "price is a string",
			body:       strings.Replace(validCommand, `"price": 0`, `"price": "123"`, 1),
			wantDetail: decodeError,
		},
		{
			name:       "trailing JSON object",
			body:       validCommand + " {}",
			wantDetail: decodeError,
		},
		{
			name:       "missing price",
			body:       strings.Replace(validCommand, `"price": 0,`, "", 1),
			wantDetail: requiredFieldsError,
		},
		{
			name:       "null latitude",
			body:       strings.Replace(validCommand, `"latitude": 0`, `"latitude": null`, 1),
			wantDetail: "both coordinates are required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			handler := New(NewMocktripCreator(ctrl), NewMockcommandRepository(ctrl))

			duplicate, err := handler.Handle(t.Context(), []byte(driverKey), []byte(tt.body))

			require.False(t, duplicate)
			require.ErrorIs(t, err, ErrInvalidCommand)
			require.ErrorContains(t, err, tt.wantDetail)
		})
	}
}

func TestHandleRejectsInvalidKafkaKey(t *testing.T) {
	tests := []struct {
		name string
		key  []byte
	}{
		{
			name: "missing key",
			key:  nil,
		},
		{
			name: "key belongs to another driver",
			key:  []byte("3a7c1e55-2f90-4b6d-9a11-6d4e0f2b8c75"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			handler := New(NewMocktripCreator(ctrl), NewMockcommandRepository(ctrl))

			duplicate, err := handler.Handle(t.Context(), tt.key, []byte(validCommand))

			require.False(t, duplicate)
			require.ErrorIs(t, err, ErrInvalidCommand)
			require.ErrorContains(t, err, "Kafka key must equal")
		})
	}
}
