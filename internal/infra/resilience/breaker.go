package resilience

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var ErrCircuitOpen = errors.New("push circuit breaker refuses request")

type BreakerConfig struct {
	FailureThreshold int
	OpenTimeout      time.Duration
	SuccessThreshold int
}

type State int64

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	default:
		return "half-open"
	}
}

type Outcome int

const (
	Ignored Outcome = iota
	Succeeded
	Failed
)

type Breaker struct {
	mu          sync.Mutex
	cfg         BreakerConfig
	clock       Clock
	state       State
	generation  uint64
	failures    int
	successes   int
	probing     bool
	openedAt    time.Time
	transitions metric.Int64Counter
}

func NewBreaker(cfg BreakerConfig, clock Clock, meter metric.Meter) (*Breaker, error) {
	if cfg.FailureThreshold <= 0 || cfg.SuccessThreshold <= 0 || cfg.OpenTimeout <= 0 {
		return nil, errors.New("circuit breaker thresholds and open timeout must be positive")
	}
	transitions, err := meter.Int64Counter("tripgo.circuitbreaker.transitions", metric.WithUnit("{transition}"))
	if err != nil {
		return nil, fmt.Errorf("create circuit breaker transitions counter: %w", err)
	}
	b := &Breaker{cfg: cfg, clock: clock, transitions: transitions}
	gauge, err := meter.Int64ObservableGauge("tripgo.circuitbreaker.state")
	if err != nil {
		return nil, fmt.Errorf("create circuit breaker state gauge: %w", err)
	}
	_, err = meter.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		observer.ObserveInt64(gauge, int64(b.State()))
		return nil
	}, gauge)
	if err != nil {
		return nil, fmt.Errorf("register circuit breaker state callback: %w", err)
	}
	return b, nil
}

func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

type Permit struct {
	breaker    *Breaker
	generation uint64
	once       sync.Once
}

// Check is a snapshot for callers that can avoid work before the real admission.
func (b *Breaker) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.canAdmit() {
		return ErrCircuitOpen
	}
	return nil
}

func (b *Breaker) canAdmit() bool {
	switch b.state {
	case Open:
		return b.clock.Now().Sub(b.openedAt) >= b.cfg.OpenTimeout
	case HalfOpen:
		return !b.probing
	default:
		return true
	}
}

// Admit allows only one probe at a time in half-open state.
func (b *Breaker) Admit(ctx context.Context) (*Permit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.canAdmit() {
		return nil, ErrCircuitOpen
	}
	if b.state == Open {
		b.transition(ctx, HalfOpen)
	}
	if b.state == HalfOpen {
		b.probing = true
	}
	return &Permit{breaker: b, generation: b.generation}, nil
}

func (p *Permit) Finish(ctx context.Context, outcome Outcome) {
	p.once.Do(func() { p.breaker.finish(ctx, p.generation, outcome) })
}

func (b *Breaker) finish(ctx context.Context, generation uint64, outcome Outcome) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Calls admitted before a transition cannot change the new state's counters.
	if generation != b.generation {
		return
	}
	switch b.state {
	case Closed:
		switch outcome {
		case Succeeded:
			b.failures = 0
		case Failed:
			b.failures++
			if b.failures >= b.cfg.FailureThreshold {
				b.transition(ctx, Open)
			}
		}
	case HalfOpen:
		b.probing = false
		switch outcome {
		case Failed:
			b.transition(ctx, Open)
		case Succeeded:
			b.successes++
			if b.successes >= b.cfg.SuccessThreshold {
				b.transition(ctx, Closed)
			}
		}
	}
}

func (b *Breaker) transition(ctx context.Context, next State) {
	from := b.state
	b.state = next
	b.generation++
	b.failures, b.successes, b.probing = 0, 0, false
	if next == Open {
		b.openedAt = b.clock.Now()
	}
	b.transitions.Add(ctx, 1, metric.WithAttributes(attribute.String("from", from.String()), attribute.String("to", next.String())))
}
