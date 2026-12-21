package tripcommands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
)

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=tripcommands
type tripCreator interface {
	ExecuteCommand(context.Context, createuc.Input, func(context.Context, uuid.UUID) (bool, error)) (bool, error)
}

type commandRepository interface {
	Register(ctx context.Context, commandID, tripID uuid.UUID) (bool, error)
}

type Handler struct {
	trips    tripCreator
	commands commandRepository
}

func New(trips tripCreator, commands commandRepository) *Handler {
	return &Handler{trips: trips, commands: commands}
}

var ErrInvalidCommand = errors.New("invalid create trip command")

type point struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type createTripCommand struct {
	ID         uuid.UUID `json:"command_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	StartPoint point     `json:"start_point"`
	EndPoint   point     `json:"end_point"`
	Price      *int64    `json:"price"`
	IssuedAt   time.Time `json:"issued_at"`
}

func (h *Handler) Handle(ctx context.Context, key, body []byte) (bool, error) {
	var cmd createTripCommand
	if err := json.Unmarshal(body, &cmd); err != nil {
		return false, fmt.Errorf("%w: decode JSON: %w", ErrInvalidCommand, err)
	}
	if cmd.ID == uuid.Nil() || cmd.IssuedAt.IsZero() || cmd.Price == nil {
		return false, fmt.Errorf("%w: command_id, issued_at and price are required", ErrInvalidCommand)
	}
	if cmd.StartPoint.Latitude == nil || cmd.StartPoint.Longitude == nil ||
		cmd.EndPoint.Latitude == nil || cmd.EndPoint.Longitude == nil {
		return false, fmt.Errorf("%w: both coordinates are required for start_point and end_point", ErrInvalidCommand)
	}

	if string(key) != cmd.DriverID.String() {
		return false, fmt.Errorf("%w: Kafka key must equal the canonical driver_id", ErrInvalidCommand)
	}

	return h.trips.ExecuteCommand(ctx, createuc.Input{
		UserID: cmd.UserID, DriverID: cmd.DriverID, Price: *cmd.Price,
		StartPoint: vobject.Coordinates{Latitude: *cmd.StartPoint.Latitude, Longitude: *cmd.StartPoint.Longitude},
		EndPoint:   vobject.Coordinates{Latitude: *cmd.EndPoint.Latitude, Longitude: *cmd.EndPoint.Longitude},
	}, func(txCtx context.Context, tripID uuid.UUID) (bool, error) {
		return h.commands.Register(txCtx, cmd.ID, tripID)
	})
}
