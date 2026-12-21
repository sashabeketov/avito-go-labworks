package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type RetryConfig struct {
	MaxAttempts int
	Initial     time.Duration
	Max         time.Duration
	Multiplier  float64
	Jitter      float64
}

type Waiter interface {
	Wait(context.Context, time.Duration) error
}

type Decision struct {
	Retry      bool
	RetryAfter *time.Duration
}

type Retry struct {
	cfg      RetryConfig
	waiter   Waiter
	random   func() float64
	attempts metric.Int64Counter
}

func NewRetry(cfg RetryConfig, waiter Waiter, random func() float64, meter metric.Meter) (*Retry, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	attempts, err := meter.Int64Counter("tripgo.retry.attempts", metric.WithUnit("{attempt}"))
	if err != nil {
		return nil, fmt.Errorf("create retry attempts counter: %w", err)
	}
	return &Retry{cfg: cfg, waiter: waiter, random: random, attempts: attempts}, nil
}

func (cfg RetryConfig) Validate() error {
	if cfg.MaxAttempts <= 0 || cfg.Initial <= 0 || cfg.Max < cfg.Initial {
		return errors.New("invalid retry attempts or backoff bounds")
	}
	if math.IsNaN(cfg.Multiplier) || math.IsInf(cfg.Multiplier, 0) || cfg.Multiplier < 1 ||
		math.IsNaN(cfg.Jitter) || cfg.Jitter <= 0 || cfg.Jitter > 1 {
		return errors.New("retry multiplier must be finite and at least 1, jitter must be in (0, 1]")
	}
	return nil
}

// Delay uses attempt zero for the wait after the first failed call.
func (r *Retry) Delay(attempt int) time.Duration {
	base := min(float64(r.cfg.Max), float64(r.cfg.Initial)*math.Pow(r.cfg.Multiplier, float64(attempt)))
	delay := base * (1 + r.cfg.Jitter*(2*r.random()-1))
	if delay >= float64(r.cfg.Max) {
		return r.cfg.Max
	}
	return time.Duration(max(0, delay))
}

func (r *Retry) Do(ctx context.Context, operation string, call func(context.Context) (Decision, error)) error {
	var lastErr error
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				r.record(ctx, operation, "exhausted")
			}
			return errors.Join(lastErr, err)
		}
		if attempt > 0 {
			r.record(ctx, operation, "retry")
		}
		decision, err := call(ctx)
		if err == nil {
			r.record(ctx, operation, "success")
			return nil
		}
		if !decision.Retry {
			return err
		}
		lastErr = err
		if attempt+1 >= r.cfg.MaxAttempts || ctx.Err() != nil {
			r.record(ctx, operation, "exhausted")
			return errors.Join(err, ctx.Err())
		}

		delay := time.Duration(0)
		if decision.RetryAfter != nil {
			delay = *decision.RetryAfter
		} else {
			delay = r.Delay(attempt)
		}
		if waitErr := r.waiter.Wait(ctx, delay); waitErr != nil {
			r.record(ctx, operation, "exhausted")
			return errors.Join(err, waitErr)
		}
	}
}

func (r *Retry) record(ctx context.Context, operation, outcome string) {
	r.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", operation), attribute.String("outcome", outcome)))
}

// ParseRetryAfter accepts the delay in seconds or the HTTP-date form.
// It returns nil when the value is absent or invalid; zero is a valid delay.
func ParseRetryAfter(value string, now time.Time) *time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		delay := time.Duration(math.MaxInt64)
		if seconds <= uint64(math.MaxInt64/int64(time.Second)) {
			delay = time.Duration(seconds) * time.Second
		}
		return &delay
	}
	date, err := http.ParseTime(value)
	if err != nil {
		return nil
	}
	delay := max(0, date.Sub(now))
	return &delay
}
