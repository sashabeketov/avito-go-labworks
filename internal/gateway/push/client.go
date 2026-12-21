package push

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pushv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/push/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/transport"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

type Client struct {
	conn     *grpc.ClientConn
	push     pushv1.PushServiceClient
	timeout  time.Duration
	duration metric.Float64Histogram
}

func New(addr string, timeout time.Duration, sdk *telemetry.Telemetry, opts ...grpc.DialOption) (*Client, error) {
	duration, err := sdk.Meter("trip-service/push").Float64Histogram("rpc.client.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create gRPC client duration histogram: %w", err)
	}
	opts = append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(sdk.TracerProvider),
			otelgrpc.WithPropagators(sdk.Propagator),
			otelgrpc.WithMeterProvider(noop.NewMeterProvider()),
		)),
	}, opts...)
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("create Push Service connection: %w", err)
	}
	return &Client{
		conn: conn, push: pushv1.NewPushServiceClient(conn), timeout: timeout, duration: duration,
	}, nil
}

func (c *Client) RequestPosition(ctx context.Context, trip model.StaleTrip) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	start := time.Now()
	_, err := c.push.SendPush(ctx, &pushv1.SendPushRequest{
		RequestId: uuid.New().String(), RecipientId: trip.DriverID.String(),
		Kind: pushv1.PushKind_PUSH_KIND_REQUEST_POSITION,
		Data: map[string]string{"trip_id": trip.TripID.String()},
	})
	code := status.Code(err)
	c.duration.Record(ctx, time.Since(start).Seconds(), transport.RPCLabels(pushv1.PushService_SendPush_FullMethodName, code))
	if err != nil {
		return fmt.Errorf("send position request (%s): %w", code, err)
	}
	return nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}
