//go:build integration

package container

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	api "github.com/sashabeketov/avito-go-labworks/internal/generated"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
)

func TestLab4WithKafkaAndPostgres(t *testing.T) {
	dsn, brokers := os.Getenv("DATABASE_URL"), os.Getenv("BROKER_BROKERS")
	require.NotEmpty(t, dsn, "set DATABASE_URL to a migrated PostgreSQL instance")
	require.NotEmpty(t, brokers, "set BROKER_BROKERS to the Kafka bootstrap addresses")

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	suffix := uuid.New().String()
	cfg := config.BrokerConfig{
		Brokers: strings.Split(brokers, ","), CommandsTopic: "trip.commands.test." + suffix,
		EventsTopic: "trip.events.test." + suffix, DLQTopic: "trip.dlq.test." + suffix, Group: "trip-service-test-" + suffix,
		RequestTimeout: 3 * time.Second, PartitionWorkers: 4, CommandTimeout: 10 * time.Second,
		RecoveryInterval: 100 * time.Millisecond, LagInterval: 200 * time.Millisecond,
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	admin := kadm.NewClient(client)
	topics := []string{cfg.CommandsTopic, cfg.EventsTopic, cfg.DLQTopic}
	created, err := admin.CreateTopics(ctx, 1, 1, nil, topics...)
	require.NoError(t, err)
	for _, topic := range topics {
		require.NoError(t, created[topic].Err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		groups, err := admin.DeleteGroups(cleanupCtx, cfg.Group)
		require.NoError(t, err)
		if groupErr := groups[cfg.Group].Err; groupErr != nil {
			require.ErrorIs(t, groupErr, kerr.GroupIDNotFound)
		}
		_, err = admin.DeleteTopics(cleanupCtx, topics...)
		require.NoError(t, err)
	})

	// CreateTopics confirms the controller accepted the request. Wait for the
	// partition leaders before exercising a publisher with record retries disabled.
	require.Eventually(t, func() bool {
		queryCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		offsets, err := admin.ListEndOffsets(queryCtx, topics...)
		return err == nil && !slices.ContainsFunc(topics, func(topic string) bool {
			offset, ok := offsets.Lookup(topic, 0)
			return !ok || offset.Err != nil
		})
	}, 5*time.Second, 100*time.Millisecond)

	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)
	app, err := New(ctx, config.Config{
		Database: config.DBConfig{
			DatabaseURL: dsn, MaxConns: 4, MaxConnLifetime: time.Minute,
			ConnectTimeout: 3 * time.Second, QueryTimeout: 3 * time.Second, PingTimeout: 3 * time.Second,
		},
		App:       config.AppConfig{ShutdownTimeout: 5 * time.Second},
		Telemetry: config.TelemetryConfig{ServiceName: "trip-service-test", Endpoint: collector.URL, Sampler: "always_on"},
		Log:       config.LogConfig{LogLevel: "error"},
		Positions: config.PositionsConfig{
			PushGRPCAddr: "localhost:1", PushTimeout: time.Second,
			CheckInterval: time.Hour, StaleAfter: time.Hour, Workers: 1, QueueSize: 1,
		},
		Broker: cfg,
		Resilience: config.ResilienceConfig{
			MaxAttempts: 3, Initial: 100 * time.Millisecond, Max: 2 * time.Second, Multiplier: 2, Jitter: 0.2,
			PushAttemptTimeout: 200 * time.Millisecond, BrokerAttemptTimeout: time.Second,
			RateLimitRPS: 20, RateLimitBurst: 40, FailureThreshold: 5, OpenTimeout: 10 * time.Second, SuccessThreshold: 2,
		},
		Cache: config.CacheConfig{TTL: time.Minute, MaxEntries: 100, Shards: 4, CleanupInterval: time.Second},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		app.StopServingGRPC()
		require.NoError(t, app.Close(shutdown))
	})

	recorder := tracetest.NewSpanRecorder()
	app.telemetry.TracerProvider.RegisterSpanProcessor(recorder)
	userID, driverID, nextDriver := uuid.New(), uuid.New(), uuid.New()
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_, err := app.pool.Exec(cleanupCtx, "DELETE FROM trips WHERE user_id = $1::uuid", userID.String())
		require.NoError(t, err)
	})

	commandID, failedID, nextID, wrongKeyID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	first := commandJSON(t, commandID, userID, driverID)
	bad := []byte("{")
	conflict := commandJSON(t, failedID, userID, driverID)
	next := commandJSON(t, nextID, userID, nextDriver)
	wrongKey := commandJSON(t, wrongKeyID, userID, uuid.New())

	parentCtx, parent := app.telemetry.Tracer("test").Start(ctx, "integration-producer")
	parentSpan := parent.SpanContext()
	parent.End()
	messages := []struct {
		key  uuid.UUID
		body []byte
	}{
		{driverID, first}, {driverID, first}, {driverID, bad}, {driverID, conflict}, {nextDriver, wrongKey}, {nextDriver, next},
	}
	for _, message := range messages {
		require.NoError(t, app.publisher.Publish(parentCtx, &kgo.Record{
			Topic: cfg.CommandsTopic, Key: []byte(message.key.String()), Value: message.body,
		}))
	}
	waitForCommit(t, ctx, admin, cfg, int64(len(messages)))
	lag, err := admin.Lag(ctx, cfg.Group)
	require.NoError(t, err)
	require.NoError(t, lag.Error())
	partition, ok := lag[cfg.Group].Lag.Lookup(cfg.CommandsTopic, 0)
	require.True(t, ok)
	require.NoError(t, partition.Err)
	require.Zero(t, partition.Lag)

	var tripID uuid.UUID
	require.NoError(t, app.pool.QueryRow(ctx, "SELECT trip_id FROM processed_commands WHERE command_id = $1::uuid", commandID.String()).Scan(&tripID))
	var trips, commands int
	require.NoError(t, app.pool.QueryRow(ctx, "SELECT count(*) FROM trips WHERE user_id = $1::uuid", userID.String()).Scan(&trips))
	require.NoError(t, app.pool.QueryRow(ctx, "SELECT count(*) FROM processed_commands WHERE command_id = ANY($1::uuid[])",
		[]string{commandID.String(), failedID.String(), nextID.String(), wrongKeyID.String()}).Scan(&commands))
	require.Equal(t, 2, trips)
	require.Equal(t, 2, commands)

	deadLetters := readRecords(t, ctx, cfg.Brokers, cfg.DLQTopic, 3)
	require.Equal(t, bad, deadLetters[0].Value)
	require.Equal(t, conflict, deadLetters[1].Value)
	require.Equal(t, "invalid_message", headerValue(deadLetters[0], "dlq.reason"))
	require.Equal(t, "2", headerValue(deadLetters[0], "dlq.original_offset"))
	require.Equal(t, "processing_error", headerValue(deadLetters[1], "dlq.reason"))
	require.Equal(t, wrongKey, deadLetters[2].Value)
	require.Equal(t, "invalid_message", headerValue(deadLetters[2], "dlq.reason"))
	require.Contains(t, headerValue(deadLetters[2], "dlq.error"), "Kafka key must equal")
	require.NotEmpty(t, headerValue(deadLetters[0], "traceparent"))
	requireKafkaTrace(t, recorder, parentSpan, len(messages))

	httpServer := httptest.NewServer(app.Handler)
	t.Cleanup(httpServer.Close)
	listener := bufconn.Listen(1 << 20)
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = app.GRPC.Serve(listener)
	}()
	t.Cleanup(func() {
		app.GRPC.Stop()
		<-serveDone
	})
	conn, err := grpc.NewClient("passthrough:///trip-service",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(app.telemetry.TracerProvider), otelgrpc.WithPropagators(app.telemetry.Propagator),
		)),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	health, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{
		Service: tripv1.TripService_ServiceDesc.ServiceName,
	})
	require.NoError(t, err)
	require.Equal(t, healthv1.HealthCheckResponse_SERVING, health.GetStatus())

	checkReflection(t, ctx, conn)

	rpcCtx, rpcRoot := app.telemetry.Tracer("test").Start(ctx, "integration-grpc-caller")
	grpcTrip, err := tripv1.NewTripServiceClient(conn).GetTrip(rpcCtx, &tripv1.GetTripRequest{TripId: tripID.String()})
	rpcRoot.End()
	require.NoError(t, err)
	httpTrip := getHTTPTrip(t, ctx, httpServer, http.MethodGet, "/api/v1/trips/"+tripID.String())
	require.Equal(t, grpcTrip.GetId(), httpTrip.Id.String())
	require.Equal(t, grpcTrip.GetDriverId(), httpTrip.DriverId.String())
	require.Equal(t, grpcTrip.GetPrice(), httpTrip.Price)
	require.True(t, grpcTrip.GetStartedAt().AsTime().Equal(httpTrip.StartedAt))
	require.Eventually(t, func() bool {
		return slices.ContainsFunc(recorder.Ended(), func(span sdktrace.ReadOnlySpan) bool {
			return span.SpanKind() == trace.SpanKindServer && span.Parent().IsRemote() &&
				span.SpanContext().TraceID() == rpcRoot.SpanContext().TraceID()
		})
	}, time.Second, 10*time.Millisecond, "gRPC server span must continue the caller trace")

	// The HTTP and gRPC reads above have populated the cache. Adding a position
	// through either transport must invalidate it before the next read.
	recordedAt := time.Now().UTC().Truncate(time.Microsecond)
	position, err := tripv1.NewTripServiceClient(conn).AddPosition(ctx, &tripv1.AddPositionRequest{
		TripId:      tripID.String(),
		Coordinates: &tripv1.Coordinates{Latitude: 59.9, Longitude: 30.3},
		RecordedAt:  timestamppb.New(recordedAt),
	})
	require.NoError(t, err)
	require.NotZero(t, position.GetId())
	refreshed := getHTTPTrip(t, ctx, httpServer, http.MethodGet, "/api/v1/trips/"+tripID.String())
	require.NotNil(t, refreshed.LastPositionAt)
	require.True(t, refreshed.LastPositionAt.Equal(recordedAt))

	finished := getHTTPTrip(t, ctx, httpServer, http.MethodPost, "/api/v1/trips/"+tripID.String()+"/finish")
	require.Equal(t, api.Completed, finished.Status)
	afterFinish, err := tripv1.NewTripServiceClient(conn).GetTrip(ctx, &tripv1.GetTripRequest{TripId: tripID.String()})
	require.NoError(t, err)
	require.Equal(t, tripv1.TripStatus_TRIP_STATUS_COMPLETED, afterFinish.GetStatus())
	require.NotNil(t, afterFinish.GetFinishedAt())
	events := readRecords(t, ctx, cfg.Brokers, cfg.EventsTopic, 1)
	require.Equal(t, tripID.String(), string(events[0].Key))
	require.Equal(t, "trip.completed", headerValue(events[0], "event_type"))
	require.NotEmpty(t, headerValue(events[0], "traceparent"))
}

func commandJSON(t *testing.T, commandID, userID, driverID uuid.UUID) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"command_id": commandID, "user_id": userID, "driver_id": driverID, "price": 1450,
		"start_point": map[string]float64{"latitude": 59.9, "longitude": 30.3},
		"end_point":   map[string]float64{"latitude": 59.92, "longitude": 30.36},
		"issued_at":   time.Now().UTC(),
	})
	require.NoError(t, err)
	return payload
}

func waitForCommit(t *testing.T, ctx context.Context, admin *kadm.Client, cfg config.BrokerConfig, offset int64) {
	t.Helper()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		queryCtx, cancel := context.WithTimeout(ctx, time.Second)
		offsets, err := admin.FetchOffsets(queryCtx, cfg.Group)
		cancel()
		if committed, ok := offsets.Lookup(cfg.CommandsTopic, 0); err == nil && ok && committed.Err == nil && committed.At == offset {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("consumer group %s did not commit offset %d: %v", cfg.Group, offset, ctx.Err())
		case <-ticker.C:
		}
	}
}

func readRecords(t *testing.T, ctx context.Context, brokers []string, topic string, count int) []*kgo.Record {
	t.Helper()
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topic: {0: kgo.NewOffset().AtStart()}}),
	)
	require.NoError(t, err)
	defer client.Close()
	records := make([]*kgo.Record, 0, count)
	for len(records) < count {
		result := client.PollRecords(ctx, count-len(records))
		require.Empty(t, result.Errors())
		records = append(records, result.Records()...)
	}
	return records
}

func getHTTPTrip(t *testing.T, ctx context.Context, server *httptest.Server, method, path string) api.Trip {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(nil))
	require.NoError(t, err)
	res, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var trip api.Trip
	require.NoError(t, json.NewDecoder(res.Body).Decode(&trip))
	return trip
}

func headerValue(record *kgo.Record, name string) string {
	for _, header := range record.Headers {
		if header.Key == name {
			return string(header.Value)
		}
	}
	return ""
}

func requireKafkaTrace(t *testing.T, recorder *tracetest.SpanRecorder, parent trace.SpanContext, count int) {
	t.Helper()
	publishes := make(map[trace.SpanID]bool)
	for _, span := range recorder.Ended() {
		if span.Name() == "publish" && span.Parent().SpanID() == parent.SpanID() {
			publishes[span.SpanContext().SpanID()] = true
		}
	}
	require.Len(t, publishes, count)
	matchingConsumers := 0
	for _, span := range recorder.Ended() {
		if span.Name() == "consume" && publishes[span.Parent().SpanID()] {
			require.Equal(t, parent.TraceID(), span.SpanContext().TraceID())
			matchingConsumers++
		}
	}
	require.Equal(t, count, matchingConsumers)
}

func checkReflection(t *testing.T, ctx context.Context, conn *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := reflectionv1.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&reflectionv1.ServerReflectionRequest{
		MessageRequest: &reflectionv1.ServerReflectionRequest_ListServices{ListServices: "*"},
	}))
	reply, err := stream.Recv()
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(reply.GetListServicesResponse().GetService(), func(service *reflectionv1.ServiceResponse) bool {
		return service.GetName() == tripv1.TripService_ServiceDesc.ServiceName
	}))
	require.NoError(t, stream.CloseSend())
}
