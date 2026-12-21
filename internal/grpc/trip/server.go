package trip

import (
	"context"

	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/addposition"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/create"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/finish"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/get"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/trip/listpositions"
)

type Server struct {
	tripv1.UnimplementedTripServiceServer
	create        *create.Handler
	get           *get.Handler
	finish        *finish.Handler
	addPosition   *addposition.Handler
	listPositions *listpositions.Handler
}

func New(
	createTrip *create.Handler, getTrip *get.Handler, finishTrip *finish.Handler,
	addPosition *addposition.Handler, listPositions *listpositions.Handler,
) *Server {
	return &Server{
		create: createTrip, get: getTrip, finish: finishTrip, addPosition: addPosition, listPositions: listPositions,
	}
}

func (s *Server) CreateTrip(ctx context.Context, req *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	return s.create.CreateTrip(ctx, req)
}

func (s *Server) GetTrip(ctx context.Context, req *tripv1.GetTripRequest) (*tripv1.Trip, error) {
	return s.get.GetTrip(ctx, req)
}

func (s *Server) FinishTrip(ctx context.Context, req *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	return s.finish.FinishTrip(ctx, req)
}

func (s *Server) AddPosition(ctx context.Context, req *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	return s.addPosition.AddPosition(ctx, req)
}

func (s *Server) ListPositions(ctx context.Context, req *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	return s.listPositions.ListPositions(ctx, req)
}
