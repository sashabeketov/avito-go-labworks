package cache

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

//go:generate go tool mockgen -source=cache.go -destination=mocks_test.go -package=cache
type tripRepository interface {
	GetByID(context.Context, uuid.UUID) (model.Trip, error)
}

type timeSource interface {
	Now() time.Time
}

type entry struct {
	id        uuid.UUID
	trip      model.Trip
	expiresAt time.Time
}

type flight struct {
	done          chan struct{}
	value         model.Trip
	err           error
	invalidated   bool
	ownerCanceled bool
}

type shard struct {
	mu       sync.Mutex
	entries  map[uuid.UUID]*list.Element
	lru      list.List
	flights  map[uuid.UUID]*flight
	capacity int
}

type Cache struct {
	repo      tripRepository
	clock     timeSource
	cfg       config.CacheConfig
	seed      maphash.Seed
	shards    []shard
	size      atomic.Int64
	requests  metric.Int64Counter
	evictions metric.Int64Counter
}

func New(cfg config.CacheConfig, repo tripRepository, clock timeSource, meter metric.Meter) (*Cache, error) {
	if cfg.TTL <= 0 || cfg.CleanupInterval <= 0 || cfg.Shards <= 0 || cfg.MaxEntries < cfg.Shards {
		return nil, errors.New("cache requires positive durations and at least one entry per shard")
	}
	c := &Cache{repo: repo, clock: clock, cfg: cfg, seed: maphash.MakeSeed(), shards: make([]shard, cfg.Shards)}
	for i := range c.shards {
		s := &c.shards[i]
		s.capacity = cfg.MaxEntries / cfg.Shards
		if i < cfg.MaxEntries%cfg.Shards {
			s.capacity++
		}
		s.entries = make(map[uuid.UUID]*list.Element)
		s.flights = make(map[uuid.UUID]*flight)
	}
	if err := c.registerMetrics(meter); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Cache) registerMetrics(meter metric.Meter) error {
	var err error
	c.requests, err = meter.Int64Counter("tripgo.cache.requests", metric.WithUnit("{request}"))
	if err != nil {
		return fmt.Errorf("create cache requests counter: %w", err)
	}
	c.evictions, err = meter.Int64Counter("tripgo.cache.evictions", metric.WithUnit("{entry}"))
	if err != nil {
		return fmt.Errorf("create cache evictions counter: %w", err)
	}
	size, err := meter.Int64ObservableGauge("tripgo.cache.size", metric.WithUnit("{entry}"))
	if err != nil {
		return fmt.Errorf("create cache size gauge: %w", err)
	}
	_, err = meter.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		observer.ObserveInt64(size, c.size.Load())
		return nil
	}, size)
	if err != nil {
		return fmt.Errorf("register cache size callback: %w", err)
	}
	return nil
}

func (c *Cache) shardFor(id uuid.UUID) *shard {
	return &c.shards[maphash.Bytes(c.seed, id[:])%uint64(len(c.shards))]
}

// GetByID coalesces misses for each trip. The first caller loads synchronously;
// callers waiting on that load can cancel independently.
func (c *Cache) GetByID(ctx context.Context, id uuid.UUID) (model.Trip, error) {
	s := c.shardFor(id)
	counted := false
	for {
		if err := ctx.Err(); err != nil {
			return model.Trip{}, err
		}
		s.mu.Lock()
		if item := s.entries[id]; item != nil {
			cached := item.Value.(entry)
			if c.clock.Now().Before(cached.expiresAt) {
				s.lru.MoveToFront(item)
				s.mu.Unlock()
				if !counted {
					c.recordRequest(ctx, "hit")
				}
				return cloneTrip(cached.trip), nil
			}
			c.remove(ctx, s, item, "ttl")
		}
		load, exists := s.flights[id]
		if !exists {
			load = &flight{done: make(chan struct{})}
			s.flights[id] = load
		}
		s.mu.Unlock()

		if !counted {
			c.recordRequest(ctx, "miss")
			counted = true
		}
		if !exists {
			c.load(ctx, id, s, load)
		}

		select {
		case <-ctx.Done():
			return model.Trip{}, ctx.Err()
		case <-load.done:
			if load.invalidated || load.ownerCanceled {
				continue
			}
			return cloneTrip(load.value), load.err
		}
	}
}

func (c *Cache) recordRequest(ctx context.Context, result string) {
	c.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

func (c *Cache) load(ctx context.Context, id uuid.UUID, s *shard, load *flight) {
	defer func() {
		if value := recover(); value != nil {
			s.mu.Lock()
			if s.flights[id] == load {
				c.invalidateFlight(s, id)
			}
			s.mu.Unlock()
			panic(value)
		}
	}()
	value, err := c.repo.GetByID(ctx, id)

	s.mu.Lock()
	defer s.mu.Unlock()
	// Invalidation detaches a flight. A load that began before a write
	// can no longer update the cache or provide an obsolete result.
	if s.flights[id] != load {
		return
	}
	delete(s.flights, id)
	load.value, load.err = cloneTrip(value), err
	load.ownerCanceled = ctx.Err() != nil
	if err == nil && !load.ownerCanceled {
		c.store(ctx, s, id, load.value)
	}
	close(load.done)
}

func (c *Cache) store(ctx context.Context, s *shard, id uuid.UUID, value model.Trip) {
	if len(s.entries) >= s.capacity {
		oldest := s.lru.Back()
		reason := "size"
		if !c.clock.Now().Before(oldest.Value.(entry).expiresAt) {
			reason = "ttl"
		}
		c.remove(ctx, s, oldest, reason)
	}
	s.entries[id] = s.lru.PushFront(entry{id: id, trip: value, expiresAt: c.clock.Now().Add(c.cfg.TTL)})
	c.size.Add(1)
}

func (c *Cache) remove(ctx context.Context, s *shard, item *list.Element, reason string) {
	delete(s.entries, item.Value.(entry).id)
	s.lru.Remove(item)
	c.size.Add(-1)
	if reason != "" {
		c.evictions.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
}

// Invalidate is called only after a successful database transaction.
func (c *Cache) Invalidate(ctx context.Context, id uuid.UUID) {
	s := c.shardFor(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if item := s.entries[id]; item != nil {
		c.remove(ctx, s, item, "")
	}
	c.invalidateFlight(s, id)
}

func (c *Cache) invalidateFlight(s *shard, id uuid.UUID) {
	if load := s.flights[id]; load != nil {
		delete(s.flights, id)
		load.invalidated = true
		close(load.done)
	}
}

// Run uses one ticker for all shards and stops with the application.
func (c *Cache) Run(ctx context.Context) {
	ticker := time.NewTicker(c.cfg.CleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.cleanup(ctx)
		}
	}
}

func (c *Cache) cleanup(ctx context.Context) {
	now := c.clock.Now()
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		for _, item := range s.entries {
			if !now.Before(item.Value.(entry).expiresAt) {
				c.remove(ctx, s, item, "ttl")
			}
		}
		s.mu.Unlock()
	}
}

func cloneTrip(trip model.Trip) model.Trip {
	if trip.FinishedAt != nil {
		finishedAt := *trip.FinishedAt
		trip.FinishedAt = &finishedAt
	}
	if trip.LastPositionAt != nil {
		lastPositionAt := *trip.LastPositionAt
		trip.LastPositionAt = &lastPositionAt
	}
	return trip
}
