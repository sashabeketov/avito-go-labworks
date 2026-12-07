package list_test

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
	"github.com/sashabeketov/avito-go-labworks/internal/usecase/position/list"
)

func TestListPositionsChecksTripBeforeReadingRoute(t *testing.T) {
	ctrl := gomock.NewController(t)
	trips := NewMocktripRepository(ctrl)
	positions := NewMockpositionRepository(ctrl)
	ctx := context.Background()
	id := uuid.New()
	trips.EXPECT().GetByID(ctx, id).Return(model.Trip{ID: id}, nil)
	positions.EXPECT().ListByTrip(ctx, id, model.PositionFilter{}).Return([]model.TripPosition{}, nil)
	got, err := list.New(trips, positions).Execute(ctx, id)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestListPositionsReturnsNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	trips := NewMocktripRepository(ctrl)
	positions := NewMockpositionRepository(ctrl)
	ctx := context.Background()
	id := uuid.New()
	trips.EXPECT().GetByID(ctx, id).Return(model.Trip{}, trip.ErrTripNotFound)
	_, err := list.New(trips, positions).Execute(ctx, id)
	require.ErrorIs(t, err, trip.ErrTripNotFound)
}

func TestListPositionsPassesFilterToRepository(t *testing.T) {
	ctrl := gomock.NewController(t)
	trips := NewMocktripRepository(ctrl)
	repository := NewMockpositionRepository(ctrl)
	ctx := t.Context()
	id := uuid.New()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	before, after := now.Add(-time.Second), now.Add(time.Second)
	filter := model.PositionFilter{From: &before, To: &after, Limit: 1}
	items := []model.TripPosition{{ID: 1, TripID: id, RecordedAt: now}}

	trips.EXPECT().GetByID(ctx, id).Return(model.Trip{ID: id}, nil)
	repository.EXPECT().ListByTrip(ctx, id, filter).Return(items, nil)
	positions, err := list.New(trips, repository).ExecuteFiltered(ctx, id, filter)
	require.NoError(t, err)
	require.Equal(t, items, positions)
}

func TestListPositionsRejectsInvalidFilters(t *testing.T) {
	ctrl := gomock.NewController(t)
	useCase := list.New(NewMocktripRepository(ctrl), NewMockpositionRepository(ctrl))
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	before := now.Add(-time.Second)
	for _, filter := range []model.PositionFilter{{Limit: -1}, {From: &now, To: &before}} {
		_, err := useCase.ExecuteFiltered(t.Context(), uuid.New(), filter)
		require.ErrorIs(t, err, trip.ErrInvalidTrip)
	}
}
