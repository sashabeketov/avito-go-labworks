package listpositions

import (
	"context"
	"uuid"

	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/rpcmap"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=listpositions
type useCase interface {
	ExecuteFiltered(context.Context, uuid.UUID, model.PositionFilter) ([]model.TripPosition, error)
}

type Handler struct {
	useCase useCase
}

func New(useCase useCase) *Handler {
	return &Handler{useCase: useCase}
}

func (h *Handler) ListPositions(ctx context.Context, req *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	id, err := rpcmap.ID("trip_id", req.GetTripId())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	from, err := rpcmap.Time("from", req.GetFrom())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	to, err := rpcmap.Time("to", req.GetTo())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	items, err := h.useCase.ExecuteFiltered(ctx, id, model.PositionFilter{From: from, To: to, Limit: req.GetLimit()})
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	response := &tripv1.ListPositionsResponse{Positions: make([]*tripv1.Position, 0, len(items))}
	for _, item := range items {
		response.Positions = append(response.Positions, rpcmap.Position(item))
	}
	return response, nil
}
