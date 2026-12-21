package resilience

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
)

type testClock struct {
	elapsed atomic.Int64
}

func (c *testClock) Now() time.Time {
	return time.Unix(0, c.elapsed.Load()).UTC()
}

func (c *testClock) advance(duration time.Duration) {
	c.elapsed.Add(int64(duration))
}

func TestLimiterRefillsTenTokensPerSecond(t *testing.T) {
	clock := &testClock{}
	limiter, err := NewLimiter(10, 1, clock, noop.NewMeterProvider().Meter("test"))
	require.NoError(t, err)
	require.NoError(t, limiter.Allow(t.Context(), "push"))

	for range 10 {
		require.ErrorIs(t, limiter.Allow(t.Context(), "push"), ErrRateLimited)
		clock.advance(100 * time.Millisecond)
		require.NoError(t, limiter.Allow(t.Context(), "push"))
	}
	require.ErrorIs(t, limiter.Allow(t.Context(), "push"), ErrRateLimited)
}

func TestLimiterConcurrentBurst(t *testing.T) {
	clock := &testClock{}
	limiter, err := NewLimiter(10, 10, clock, noop.NewMeterProvider().Meter("test"))
	require.NoError(t, err)
	var allowed atomic.Int64
	var group sync.WaitGroup
	for range 100 {
		group.Go(func() {
			if limiter.Allow(t.Context(), "push") == nil {
				allowed.Add(1)
			}
		})
	}
	group.Wait()
	require.EqualValues(t, 10, allowed.Load())
	clock.advance(time.Hour)
	for range 10 {
		require.NoError(t, limiter.Allow(t.Context(), "push"))
	}
	require.ErrorIs(t, limiter.Allow(t.Context(), "push"), ErrRateLimited)
}
