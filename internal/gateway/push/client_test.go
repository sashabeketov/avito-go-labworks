package push_test

import (
	"context"
	"net"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/sashabeketov/avito-go-labworks/internal/gateway/push"
	pushv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/push/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

type stub struct {
	pushv1.UnimplementedPushServiceServer
	code     codes.Code
	requests chan *pushv1.SendPushRequest
}

func (s *stub) SendPush(ctx context.Context, req *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
	s.requests <- req
	if s.code == codes.DeadlineExceeded {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.code != codes.OK {
		return nil, status.Error(s.code, "stub error")
	}
	return &pushv1.SendPushResponse{}, nil
}

func TestRequestPosition(t *testing.T) {
	for _, test := range []struct {
		code  codes.Code
		label int64
	}{
		{codes.OK, 0}, {codes.Unavailable, 14}, {codes.DeadlineExceeded, 4}, {codes.ResourceExhausted, 8},
	} {
		t.Run(test.code.String(), func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			sdk := &telemetry.Telemetry{
				TracerProvider: sdktrace.NewTracerProvider(), MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
				Propagator: propagation.TraceContext{},
			}
			listener := bufconn.Listen(1 << 20)
			server := grpc.NewServer()
			stub := &stub{code: test.code, requests: make(chan *pushv1.SendPushRequest, 1)}
			pushv1.RegisterPushServiceServer(server, stub)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = server.Serve(listener)
			}()
			t.Cleanup(func() {
				server.Stop()
				<-done
			})

			client, err := push.New("passthrough:///push", 500*time.Millisecond, sdk,
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
					return listener.DialContext(ctx)
				}))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, client.Close()) })

			trip := model.StaleTrip{TripID: uuid.New(), DriverID: uuid.New()}
			err = client.RequestPosition(t.Context(), trip)
			require.Equal(t, test.code, status.Code(err))
			select {
			case request := <-stub.requests:
				_, err := uuid.Parse(request.GetRequestId())
				require.NoError(t, err)
				require.Equal(t, trip.DriverID.String(), request.GetRecipientId())
				require.Equal(t, pushv1.PushKind_PUSH_KIND_REQUEST_POSITION, request.GetKind())
				require.Equal(t, trip.TripID.String(), request.GetData()["trip_id"])
			default:
				t.Fatal("Push Service did not receive a request")
			}

			var collected metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &collected))
			require.Len(t, collected.ScopeMetrics, 1)
			instrument := collected.ScopeMetrics[0].Metrics[0]
			require.Equal(t, "rpc.client.duration", instrument.Name)
			points := instrument.Data.(metricdata.Histogram[float64]).DataPoints
			require.Len(t, points, 1)
			code, ok := points[0].Attributes.Value("rpc.grpc.status_code")
			require.True(t, ok)
			require.Equal(t, test.label, code.AsInt64())
		})
	}
}
