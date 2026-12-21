package finish

import (
	"context"
	"uuid"

	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/rpcmap"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=finish
type useCase interface {
	Execute(context.Context, uuid.UUID) (model.Trip, error)
}

type Handler struct {
	useCase useCase
}

func New(useCase useCase) *Handler {
	return &Handler{useCase: useCase}
}

func (h *Handler) FinishTrip(ctx context.Context, req *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	id, err := rpcmap.ID("trip_id", req.GetTripId())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	value, err := h.useCase.Execute(ctx, id)
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	return rpcmap.Trip(value), nil
}
