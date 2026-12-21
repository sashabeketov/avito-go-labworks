package addposition

import (
	"context"
	"time"

	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/rpcmap"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/position/create"
)

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=addposition
type useCase interface {
	Execute(context.Context, createuc.Input) (model.TripPosition, error)
}

type Handler struct {
	useCase useCase
}

func New(useCase useCase) *Handler {
	return &Handler{useCase: useCase}
}

func (h *Handler) AddPosition(ctx context.Context, req *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	id, err := rpcmap.ID("trip_id", req.GetTripId())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	point, err := rpcmap.Coordinates("coordinates", req.GetCoordinates())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	recordedAt, err := rpcmap.Time("recorded_at", req.GetRecordedAt())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	var recordedTime time.Time
	if recordedAt != nil {
		recordedTime = *recordedAt
	}
	value, err := h.useCase.Execute(ctx, createuc.Input{TripID: id, Coordinates: point, RecordedAt: recordedTime})
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	return rpcmap.Position(value), nil
}
