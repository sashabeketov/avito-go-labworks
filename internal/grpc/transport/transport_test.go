package transport_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/transport"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
)

type tripService struct {
	tripv1.UnimplementedTripServiceServer
}

func (tripService) GetTrip(_ context.Context, req *tripv1.GetTripRequest) (*tripv1.Trip, error) {
	if req.GetTripId() == "panic" {
		panic("private exception")
	}
	return &tripv1.Trip{Id: req.GetTripId()}, nil
}

func TestRecoverRecordsInternalAndServerStaysAvailable(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	sdk := &telemetry.Telemetry{
		TracerProvider: sdktrace.NewTracerProvider(),
		MeterProvider:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		Propagator:     propagation.TraceContext{},
	}
	var logs bytes.Buffer
	options, err := transport.ServerOptions(slog.New(slog.NewJSONHandler(&logs, nil)), sdk)
	require.NoError(t, err)
	server := grpc.NewServer(options...)
	tripv1.RegisterTripServiceServer(server, tripService{})
	listener := bufconn.Listen(1 << 20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		<-done
	})

	conn, err := grpc.NewClient("passthrough:///trip-service",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	client := tripv1.NewTripServiceClient(conn)

	_, err = client.GetTrip(t.Context(), &tripv1.GetTripRequest{TripId: "panic"})
	require.Equal(t, codes.Internal, status.Code(err))
	require.Equal(t, "internal server error", status.Convert(err).Message())
	trip, err := client.GetTrip(t.Context(), &tripv1.GetTripRequest{TripId: "still alive"})
	require.NoError(t, err)
	require.Equal(t, "still alive", trip.GetId())

	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &metrics))
	require.Len(t, metrics.ScopeMetrics, 1)
	require.Len(t, metrics.ScopeMetrics[0].Metrics, 1)
	duration := metrics.ScopeMetrics[0].Metrics[0]
	require.Equal(t, "rpc.server.duration", duration.Name)
	points := duration.Data.(metricdata.Histogram[float64]).DataPoints
	counts := make(map[int64]uint64, len(points))
	for _, point := range points {
		code, ok := point.Attributes.Value("rpc.grpc.status_code")
		require.True(t, ok)
		counts[code.AsInt64()] = point.Count
	}
	require.Equal(t, map[int64]uint64{int64(codes.OK): 1, int64(codes.Internal): 1}, counts)

	// Stop the server before reading the log buffer written by its RPC goroutines.
	server.GracefulStop()
	require.Contains(t, logs.String(), "private exception")
	require.Contains(t, logs.String(), "goroutine ")
	require.Equal(t, 1, bytes.Count(logs.Bytes(), []byte(`"level":"ERROR"`)))
}
