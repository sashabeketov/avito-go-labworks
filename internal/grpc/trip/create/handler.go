package create

import (
	"context"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/rpcmap"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
)

//go:generate go tool mockgen -source=handler.go -destination=mocks_test.go -package=create
type useCase interface {
	Execute(context.Context, createuc.Input) (model.Trip, error)
}

type Handler struct {
	useCase useCase
}

func New(useCase useCase) *Handler {
	return &Handler{useCase: useCase}
}

func (h *Handler) CreateTrip(ctx context.Context, req *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	userID, err := rpcmap.ID("user_id", req.GetUserId())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	driverID, err := rpcmap.ID("driver_id", req.GetDriverId())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	start, err := rpcmap.Coordinates("start_point", req.GetStartPoint())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	end, err := rpcmap.Coordinates("end_point", req.GetEndPoint())
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	if req.Price == nil {
		return nil, rpcmap.Error(ctx, &trip.ValidationError{Field: "price", Reason: "must be provided"})
	}
	value, err := h.useCase.Execute(ctx, createuc.Input{
		UserID: userID, DriverID: driverID, StartPoint: start, EndPoint: end, Price: req.GetPrice(),
	})
	if err != nil {
		return nil, rpcmap.Error(ctx, err)
	}
	return rpcmap.Trip(value), nil
}
