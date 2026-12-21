package resilience

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
)

func testBreaker(t *testing.T) (*Breaker, *testClock) {
	t.Helper()
	clock := &testClock{}
	b, err := NewBreaker(BreakerConfig{FailureThreshold: 2, OpenTimeout: time.Second, SuccessThreshold: 2},
		clock, noop.NewMeterProvider().Meter("test"))
	require.NoError(t, err)
	return b, clock
}

func completeCall(t *testing.T, b *Breaker, outcome Outcome) {
	t.Helper()
	permit, err := b.Admit(t.Context())
	require.NoError(t, err)
	permit.Finish(t.Context(), outcome)
}

func TestBreakerOpensProbesAndCloses(t *testing.T) {
	b, clock := testBreaker(t)
	completeCall(t, b, Failed)
	require.Equal(t, Closed, b.State())
	completeCall(t, b, Failed)
	require.Equal(t, Open, b.State())
	_, err := b.Admit(t.Context())
	require.ErrorIs(t, err, ErrCircuitOpen)

	clock.advance(time.Second)
	probe, err := b.Admit(t.Context())
	require.NoError(t, err)
	require.Equal(t, HalfOpen, b.State())
	_, err = b.Admit(t.Context())
	require.ErrorIs(t, err, ErrCircuitOpen)
	probe.Finish(t.Context(), Succeeded)
	require.Equal(t, HalfOpen, b.State())
	completeCall(t, b, Succeeded)
	require.Equal(t, Closed, b.State())
}

func TestBreakerFailedProbeRestartsOpenTimeout(t *testing.T) {
	b, clock := testBreaker(t)
	completeCall(t, b, Failed)
	completeCall(t, b, Failed)
	clock.advance(time.Second)
	completeCall(t, b, Ignored)
	require.Equal(t, HalfOpen, b.State())
	completeCall(t, b, Failed)
	require.Equal(t, Open, b.State())
	clock.advance(999 * time.Millisecond)
	_, err := b.Admit(t.Context())
	require.ErrorIs(t, err, ErrCircuitOpen)
	clock.advance(time.Millisecond)
	completeCall(t, b, Succeeded)
	require.Equal(t, HalfOpen, b.State())
}

func TestBreakerIgnoresResultsFromPreviousGeneration(t *testing.T) {
	b, clock := testBreaker(t)
	old, err := b.Admit(t.Context())
	require.NoError(t, err)
	completeCall(t, b, Failed)
	completeCall(t, b, Failed)
	clock.advance(time.Second)
	probe, err := b.Admit(t.Context())
	require.NoError(t, err)

	old.Finish(t.Context(), Failed)
	require.Equal(t, HalfOpen, b.State())
	probe.Finish(t.Context(), Succeeded)
	completeCall(t, b, Succeeded)
	require.Equal(t, Closed, b.State())

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = b.Admit(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestBreakerAllowsOnlyOneConcurrentProbe(t *testing.T) {
	b, clock := testBreaker(t)
	completeCall(t, b, Failed)
	completeCall(t, b, Failed)
	clock.advance(time.Second)

	permits := make(chan *Permit, 100)
	var group sync.WaitGroup
	for range 100 {
		group.Go(func() {
			if permit, err := b.Admit(t.Context()); err == nil {
				permits <- permit
			}
		})
	}
	group.Wait()
	close(permits)
	require.Len(t, permits, 1)
	for permit := range permits {
		permit.Finish(t.Context(), Succeeded)
	}
	completeCall(t, b, Succeeded)
	require.Equal(t, Closed, b.State())
}
