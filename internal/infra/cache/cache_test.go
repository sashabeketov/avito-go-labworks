package cache

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/goleak"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/clock"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func testCache(t *testing.T, repo tripRepository, entries, shards int) *Cache {
	t.Helper()
	cached, err := New(config.CacheConfig{
		TTL: time.Second, MaxEntries: entries, Shards: shards, CleanupInterval: 100 * time.Millisecond,
	}, repo, clock.System{}, noop.NewMeterProvider().Meter("test"))
	require.NoError(t, err)
	return cached
}

func TestCacheHitAndInvalidation(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := NewMocktripRepository(ctrl)
	id := uuid.New()
	ctx := t.Context()
	active := model.Trip{ID: id, Status: vobject.TripStatusActive}
	now := time.Now().UTC()
	completed := model.Trip{ID: id, Status: vobject.TripStatusCompleted, FinishedAt: &now}
	gomock.InOrder(
		repo.EXPECT().GetByID(ctx, id).Return(active, nil),
		repo.EXPECT().GetByID(ctx, id).Return(completed, nil),
	)
	cached := testCache(t, repo, 4, 2)

	first, err := cached.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, active, first)
	second, err := cached.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, first, second)

	cached.Invalidate(ctx, id)
	updated, err := cached.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, completed, updated)
	// Returned pointers must never alias the stored value.
	*updated.FinishedAt = time.Time{}
	again, err := cached.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, &now, again.FinishedAt)
}

func TestCacheDoesNotStoreRepositoryErrors(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := NewMocktripRepository(ctrl)
	id := uuid.New()
	ctx := t.Context()
	gomock.InOrder(
		repo.EXPECT().GetByID(ctx, id).Return(model.Trip{}, trip.ErrTripNotFound),
		repo.EXPECT().GetByID(ctx, id).Return(model.Trip{ID: id}, nil),
	)
	cached := testCache(t, repo, 2, 1)
	_, err := cached.GetByID(ctx, id)
	require.ErrorIs(t, err, trip.ErrTripNotFound)
	require.Zero(t, cached.size.Load())
	found, err := cached.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, id, found.ID)
}

func TestCacheTTLAndCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := NewMocktripRepository(ctrl)
		id := uuid.New()
		ctx := t.Context()
		repo.EXPECT().GetByID(ctx, id).Return(model.Trip{ID: id}, nil).Times(2)
		cached := testCache(t, repo, 2, 1)

		_, err := cached.GetByID(ctx, id)
		require.NoError(t, err)
		require.EqualValues(t, 1, cached.size.Load())

		require.NoError(t, (clock.System{}).Wait(ctx, time.Second))
		_, err = cached.GetByID(ctx, id)
		require.NoError(t, err)

		cleanupCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			cached.Run(cleanupCtx)
		}()
		synctest.Wait()
		require.NoError(t, (clock.System{}).Wait(ctx, 1100*time.Millisecond))
		synctest.Wait()
		require.Zero(t, cached.size.Load())
		cancel()
		<-done
	})
}

func TestCacheEvictsLeastRecentlyUsed(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := NewMocktripRepository(ctrl)
	ctx := t.Context()
	first, second, third := uuid.New(), uuid.New(), uuid.New()
	gomock.InOrder(
		repo.EXPECT().GetByID(ctx, first).Return(model.Trip{ID: first}, nil),
		repo.EXPECT().GetByID(ctx, second).Return(model.Trip{ID: second}, nil),
		repo.EXPECT().GetByID(ctx, third).Return(model.Trip{ID: third}, nil),
		repo.EXPECT().GetByID(ctx, second).Return(model.Trip{ID: second}, nil),
	)
	cached := testCache(t, repo, 2, 1)
	for _, id := range []uuid.UUID{first, second, first, third, second} {
		value, err := cached.GetByID(ctx, id)
		require.NoError(t, err)
		require.Equal(t, id, value.ID)
	}
	require.EqualValues(t, 2, cached.size.Load())
}

func TestCacheCoalescesOneHundredConcurrentMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := NewMocktripRepository(ctrl)
		id := uuid.New()
		started, release := make(chan struct{}), make(chan struct{})
		repo.EXPECT().GetByID(gomock.Any(), id).
			DoAndReturn(func(_ context.Context, id uuid.UUID) (model.Trip, error) {
				close(started)
				<-release
				return model.Trip{ID: id}, nil
			})
		cached := testCache(t, repo, 16, 4)

		type result struct {
			value model.Trip
			err   error
		}
		results := make(chan result, 100)
		var group sync.WaitGroup
		for range 100 {
			group.Go(func() {
				value, err := cached.GetByID(t.Context(), id)
				results <- result{value: value, err: err}
			})
		}
		<-started
		synctest.Wait()
		close(release)
		group.Wait()
		close(results)
		for result := range results {
			require.NoError(t, result.err)
			require.Equal(t, id, result.value.ID)
		}
	})
}

func TestCacheInvalidationDiscardsInflightStaleValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := NewMocktripRepository(ctrl)
		id := uuid.New()
		started, release := make(chan struct{}), make(chan struct{})
		active := model.Trip{ID: id, Status: vobject.TripStatusActive}
		completed := model.Trip{ID: id, Status: vobject.TripStatusCompleted}
		gomock.InOrder(
			repo.EXPECT().GetByID(gomock.Any(), id).DoAndReturn(func(context.Context, uuid.UUID) (model.Trip, error) {
				close(started)
				<-release
				return active, nil
			}),
			repo.EXPECT().GetByID(gomock.Any(), id).Return(completed, nil),
		)
		cached := testCache(t, repo, 4, 2)
		type result struct {
			value model.Trip
			err   error
		}
		old := make(chan result, 1)
		go func() {
			value, err := cached.GetByID(t.Context(), id)
			old <- result{value: value, err: err}
		}()
		<-started
		cached.Invalidate(t.Context(), id)
		current, err := cached.GetByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, completed, current)

		close(release)
		got := <-old
		require.NoError(t, got.err)
		require.Equal(t, completed, got.value)
	})
}

func TestCacheCanceledOwnerDoesNotPoisonOtherWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := NewMocktripRepository(ctrl)
		id := uuid.New()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := make(chan struct{})
		gomock.InOrder(
			repo.EXPECT().GetByID(ctx, id).DoAndReturn(func(ctx context.Context, _ uuid.UUID) (model.Trip, error) {
				close(started)
				<-ctx.Done()
				return model.Trip{}, ctx.Err()
			}),
			repo.EXPECT().GetByID(t.Context(), id).Return(model.Trip{ID: id}, nil),
		)
		cached := testCache(t, repo, 2, 1)
		owner := make(chan error, 1)
		go func() {
			_, err := cached.GetByID(ctx, id)
			owner <- err
		}()
		<-started

		type result struct {
			value model.Trip
			err   error
		}
		follower := make(chan result, 1)
		go func() {
			value, err := cached.GetByID(t.Context(), id)
			follower <- result{value: value, err: err}
		}()
		synctest.Wait()
		cancel()
		require.True(t, errors.Is(<-owner, context.Canceled))
		got := <-follower
		require.NoError(t, got.err)
		require.Equal(t, id, got.value.ID)
	})
}
