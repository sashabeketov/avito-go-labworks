package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

func TestTripCompletedEvent(t *testing.T) {
	ctrl := gomock.NewController(t)
	publisher := NewMockrecordPublisher(ctrl)
	tripMetrics := NewMocktripMetrics(ctrl)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	events, err := NewTripEvents(publisher, tripMetrics, "trip.events.v1", logger, meter)
	require.NoError(t, err)

	trip := completedTrip()
	ctx := t.Context()
	var published *kgo.Record
	tripMetrics.EXPECT().Completed(ctx, trip)
	publisher.EXPECT().
		Publish(ctx, gomock.Any()).
		DoAndReturn(func(_ context.Context, record *kgo.Record) error {
			published = record
			return nil
		})

	events.Completed(ctx, trip)

	require.NotNil(t, published)
	require.Equal(t, "trip.events.v1", published.Topic)
	require.Equal(t, trip.ID.String(), string(published.Key))
	carrier := headers{published}
	require.Equal(t, "application/json", carrier.Get("content-type"))
	require.Equal(t, "trip.completed", carrier.Get("event_type"))

	var body completedEvent
	require.NoError(t, json.Unmarshal(published.Value, &body))
	require.NotEqual(t, uuid.Nil(), body.ID)
	require.Equal(t, body.ID.String(), carrier.Get("event_id"))
	require.Equal(t, body.Type, carrier.Get("event_type"))
	require.Equal(t, trip.ID, body.TripID)
	require.Equal(t, trip.UserID, body.UserID)
	require.Equal(t, trip.DriverID, body.DriverID)
	require.Equal(t, int64(trip.Price), body.Price)
	require.Equal(t, trip.StartedAt.UTC(), body.StartedAt)
	require.Equal(t, trip.FinishedAt.UTC(), body.FinishedAt)
	require.False(t, body.OccurredAt.IsZero())
	requirePublishedMetric(t, reader, "ok")
}

func TestTripCompletedEventPublishFailure(t *testing.T) {
	ctrl := gomock.NewController(t)
	publisher := NewMockrecordPublisher(ctrl)
	tripMetrics := NewMocktripMetrics(ctrl)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	events, err := NewTripEvents(publisher, tripMetrics, "trip.events.v1", logger, meter)
	require.NoError(t, err)

	trip := completedTrip()
	ctx := t.Context()
	tripMetrics.EXPECT().Completed(ctx, trip)
	publisher.EXPECT().
		Publish(ctx, gomock.Any()).
		Return(errors.New("broker unavailable"))

	events.Completed(ctx, trip)

	require.Contains(t, logs.String(), "publish trip completed event failed")
	require.Contains(t, logs.String(), "broker unavailable")
	requirePublishedMetric(t, reader, "error")
}

func completedTrip() model.Trip {
	startedAt := time.Date(2026, 8, 24, 15, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	finishedAt := startedAt.Add(time.Minute)
	return model.Trip{
		ID:       uuid.MustParse("00000000-0000-4000-8000-000000000001"),
		UserID:   uuid.MustParse("00000000-0000-4000-8000-000000000002"),
		DriverID: uuid.MustParse("00000000-0000-4000-8000-000000000003"),
		Price:    1450, StartedAt: startedAt, FinishedAt: &finishedAt,
	}
}

func requirePublishedMetric(t *testing.T, reader *sdkmetric.ManualReader, wantResult string) {
	t.Helper()

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	require.Len(t, collected.ScopeMetrics, 1)
	require.Len(t, collected.ScopeMetrics[0].Metrics, 1)
	instrument := collected.ScopeMetrics[0].Metrics[0]
	require.Equal(t, "tripgo.events.published", instrument.Name)
	points := instrument.Data.(metricdata.Sum[int64]).DataPoints
	require.Len(t, points, 1)
	require.EqualValues(t, 1, points[0].Value)

	result, ok := points[0].Attributes.Value("result")
	require.True(t, ok)
	require.Equal(t, wantResult, result.AsString())
}
