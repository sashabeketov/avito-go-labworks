package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var ErrRateLimited = errors.New("push rate limit exceeded")

type Clock interface {
	Now() time.Time
}

type Limiter struct {
	mu        sync.Mutex
	clock     Clock
	rps       float64
	burst     float64
	tokens    float64
	last      time.Time
	decisions metric.Int64Counter
}

func NewLimiter(rps float64, burst int, clock Clock, meter metric.Meter) (*Limiter, error) {
	if math.IsNaN(rps) || math.IsInf(rps, 0) || rps <= 0 || burst <= 0 {
		return nil, errors.New("rate limit and burst must be positive and finite")
	}
	decisions, err := meter.Int64Counter("tripgo.ratelimit.decisions", metric.WithUnit("{decision}"))
	if err != nil {
		return nil, fmt.Errorf("create rate limit decisions counter: %w", err)
	}
	return &Limiter{
		clock: clock, rps: rps, burst: float64(burst), tokens: float64(burst), last: clock.Now(), decisions: decisions,
	}, nil
}

// Allow rejects immediately if the bucket is empty. A denied attempt never occupies a worker waiting for a token.
func (l *Limiter) Allow(ctx context.Context, operation string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	now := l.clock.Now()
	if now.After(l.last) {
		l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rps)
		l.last = now
	}
	allowed := l.tokens >= 1
	if allowed {
		l.tokens--
	}
	l.mu.Unlock()

	result := "allowed"
	if !allowed {
		result = "throttled"
	}
	l.decisions.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", operation), attribute.String("result", result)))
	if !allowed {
		return ErrRateLimited
	}
	return nil
}
