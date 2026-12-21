package resilience

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/sashabeketov/avito-go-labworks/internal/infra/clock"
)

func newTestRetry(t *testing.T, cfg RetryConfig, random func() float64) *Retry {
	t.Helper()
	r, err := NewRetry(cfg, clock.System{}, random, noop.NewMeterProvider().Meter("test"))
	require.NoError(t, err)
	return r
}

func TestBackoffWithJitterAndCap(t *testing.T) {
	cfg := RetryConfig{MaxAttempts: 6, Initial: 100 * time.Millisecond, Max: 500 * time.Millisecond, Multiplier: 2, Jitter: 0.2}
	tests := []struct {
		name   string
		random float64
		want   []time.Duration
	}{
		{name: "lower jitter bound", random: 0, want: []time.Duration{80 * time.Millisecond, 160 * time.Millisecond, 320 * time.Millisecond, 400 * time.Millisecond}},
		{name: "midpoint", random: 0.5, want: []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 500 * time.Millisecond}},
		{name: "upper bound capped", random: 1, want: []time.Duration{120 * time.Millisecond, 240 * time.Millisecond, 480 * time.Millisecond, 500 * time.Millisecond}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			retry := newTestRetry(t, cfg, func() float64 { return tt.random })
			for i, want := range tt.want {
				require.Equal(t, want, retry.Delay(i))
			}
		})
	}
}

func TestRetryStopsAfterSuccessOrExhaustion(t *testing.T) {
	transient := errors.New("unavailable")
	permanent := errors.New("invalid request")
	tests := []struct {
		name      string
		results   []error
		wantErr   error
		wantCalls []time.Duration
	}{
		{name: "succeeds on third attempt", results: []error{transient, transient, nil}, wantCalls: []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond}},
		{name: "all attempts fail", results: []error{transient, transient, transient}, wantErr: transient, wantCalls: []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond}},
		{name: "permanent error", results: []error{permanent}, wantErr: permanent, wantCalls: []time.Duration{0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newTestRetry(t, RetryConfig{MaxAttempts: 3, Initial: 100 * time.Millisecond, Max: time.Second, Multiplier: 2, Jitter: 0.2}, func() float64 { return 0.5 })
				start := time.Now()
				calls := make([]time.Duration, 0, len(tt.wantCalls))
				err := r.Do(t.Context(), "test", func(context.Context) (Decision, error) {
					result := tt.results[len(calls)]
					calls = append(calls, time.Since(start))
					return Decision{Retry: errors.Is(result, transient)}, result
				})
				require.ErrorIs(t, err, tt.wantErr)
				require.Equal(t, tt.wantCalls, calls)
			})
		})
	}
}

func TestRetryAfterAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTestRetry(t, RetryConfig{MaxAttempts: 3, Initial: 100 * time.Millisecond, Max: time.Second, Multiplier: 2, Jitter: 0.2}, func() float64 { return 0.5 })
		transient := errors.New("throttled")
		delay := 2 * time.Second
		start := time.Now()
		calls := 0
		err := r.Do(t.Context(), "test", func(context.Context) (Decision, error) {
			calls++
			if calls == 1 {
				return Decision{Retry: true, RetryAfter: &delay}, transient
			}
			return Decision{}, nil
		})
		require.NoError(t, err)
		require.Equal(t, 2, calls)
		require.Equal(t, delay, time.Since(start))

		ctx, cancel := context.WithCancel(t.Context())
		called, done := make(chan struct{}), make(chan error, 1)
		go func() {
			done <- r.Do(ctx, "test", func(context.Context) (Decision, error) {
				close(called)
				return Decision{Retry: true, RetryAfter: &delay}, transient
			})
		}()
		<-called
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

func TestRetryBudgetInterruptsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTestRetry(t, RetryConfig{MaxAttempts: 3, Initial: time.Second, Max: 2 * time.Second, Multiplier: 2, Jitter: 0.2}, func() float64 { return 0.5 })
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		start := time.Now()
		calls := 0
		err := r.Do(ctx, "test", func(context.Context) (Decision, error) {
			calls++
			return Decision{Retry: true}, errors.New("unavailable")
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 1, calls)
		require.Equal(t, 250*time.Millisecond, time.Since(start))
	})
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		value string
		want  time.Duration
		valid bool
	}{
		{value: "2", want: 2 * time.Second, valid: true},
		{value: "0", valid: true},
		{value: "Mon, 24 Aug 2026 12:00:03 GMT", want: 3 * time.Second, valid: true},
		{value: "Mon, 24 Aug 2026 11:59:59 GMT", valid: true},
		{value: "-1"},
		{value: "invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			delay := ParseRetryAfter(tt.value, now)
			if !tt.valid {
				require.Nil(t, delay)
				return
			}
			require.NotNil(t, delay)
			require.Equal(t, tt.want, *delay)
		})
	}
}
