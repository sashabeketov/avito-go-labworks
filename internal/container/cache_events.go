package container

import (
	"context"
	"uuid"

	"github.com/sashabeketov/avito-go-labworks/internal/infra/cache"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/kafka"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
	"github.com/sashabeketov/avito-go-labworks/internal/worker/positions"
)

// cacheEvents invalidates cached reads at the existing post-commit event hooks.
type cacheEvents struct {
	cache     *cache.Cache
	metrics   *telemetry.TripEvents
	completed *kafka.TripEvents
	positions *positions.Pool
}

func (e *cacheEvents) Created(ctx context.Context, trip model.Trip) {
	e.cache.Invalidate(ctx, trip.ID)
	e.metrics.Created(ctx, trip)
}

func (e *cacheEvents) Completed(ctx context.Context, trip model.Trip) {
	e.cache.Invalidate(ctx, trip.ID)
	e.completed.Completed(ctx, trip)
}

func (e *cacheEvents) PositionSaved(ctx context.Context, tripID uuid.UUID) {
	e.cache.Invalidate(ctx, tripID)
	e.positions.PositionSaved(ctx, tripID)
}
