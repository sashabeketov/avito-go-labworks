package push

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
	"uuid"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pushv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/push/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/transport"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/resilience"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

const operation = "push"

type Protection struct {
	Retry          *resilience.Retry
	Limiter        *resilience.Limiter
	Breaker        *resilience.Breaker
	AttemptTimeout time.Duration
}

type Client struct {
	conn       *grpc.ClientConn
	push       pushv1.PushServiceClient
	timeout    time.Duration
	protection Protection
	duration   metric.Float64Histogram
}

func New(addr string, timeout time.Duration, sdk *telemetry.Telemetry, protection Protection, opts ...grpc.DialOption) (*Client, error) {
	if timeout <= 0 || protection.AttemptTimeout <= 0 || protection.Retry == nil || protection.Limiter == nil || protection.Breaker == nil {
		return nil, errors.New("push client requires positive timeouts and all resilience components")
	}
	duration, err := sdk.Meter("trip-service/push").Float64Histogram("rpc.client.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create gRPC client duration histogram: %w", err)
	}
	opts = append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(sdk.TracerProvider),
			otelgrpc.WithPropagators(sdk.Propagator),
			otelgrpc.WithMeterProvider(noop.NewMeterProvider()),
		)),
	}, opts...)
	// A single host:port is supplied by tripgoctl. The passthrough resolver
	// lets the network dialer try both IPv4 and IPv6 addresses. Explicit
	// resolver targets are preserved.
	if _, _, err := net.SplitHostPort(addr); err == nil {
		addr = "passthrough:///" + addr
	}
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("create Push Service connection: %w", err)
	}
	return &Client{
		conn: conn, push: pushv1.NewPushServiceClient(conn), timeout: timeout,
		protection: protection, duration: duration,
	}, nil
}

// CanRequestPosition is a cheap preliminary check. Admission is checked again
// for every actual call, including retries.
func (c *Client) CanRequestPosition(ctx context.Context) error {
	return c.protection.Breaker.Check(ctx)
}

func (c *Client) RequestPosition(ctx context.Context, trip model.StaleTrip) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	request := &pushv1.SendPushRequest{
		RequestId: uuid.New().String(), RecipientId: trip.DriverID.String(),
		Kind: pushv1.PushKind_PUSH_KIND_REQUEST_POSITION,
		Data: map[string]string{"trip_id": trip.TripID.String()},
	}
	return c.protection.Retry.Do(ctx, operation, func(ctx context.Context) (resilience.Decision, error) {
		return c.send(ctx, request)
	})
}

func (c *Client) send(ctx context.Context, request *pushv1.SendPushRequest) (resilience.Decision, error) {
	permit, err := c.protection.Breaker.Admit(ctx)
	if err != nil {
		return resilience.Decision{}, err
	}
	outcome := resilience.Ignored
	defer func() { permit.Finish(ctx, outcome) }()

	if err := c.protection.Limiter.Allow(ctx, operation); err != nil {
		return resilience.Decision{}, err
	}

	attemptCtx, cancel := context.WithTimeout(ctx, c.protection.AttemptTimeout)
	defer cancel()
	var header, trailer metadata.MD
	start := time.Now()
	_, err = c.push.SendPush(attemptCtx, request, grpc.Header(&header), grpc.Trailer(&trailer))
	code := status.Code(err)
	c.duration.Record(ctx, time.Since(start).Seconds(), transport.RPCLabels(pushv1.PushService_SendPush_FullMethodName, code))
	if err == nil {
		outcome = resilience.Succeeded
		return resilience.Decision{}, nil
	}

	decision := resilience.Decision{}
	switch code {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Internal:
		decision.Retry = true
		outcome = resilience.Failed
	}
	if code == codes.ResourceExhausted {
		decision.RetryAfter = retryAfter(header, trailer, time.Now())
	}
	return decision, fmt.Errorf("send position request (%s): %w", code, err)
}

func retryAfter(header, trailer metadata.MD, now time.Time) *time.Duration {
	for _, md := range []metadata.MD{trailer, header} {
		for _, value := range md.Get("retry-after") {
			if delay := resilience.ParseRetryAfter(value, now); delay != nil {
				return delay
			}
		}
	}
	return nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}
