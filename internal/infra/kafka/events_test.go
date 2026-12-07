package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	for _, failure := range []error{nil, errors.New("broker unavailable")} {
		ctrl := gomock.NewController(t)
		publisher := NewMockrecordPublisher(ctrl)
		tripMetrics := NewMocktripMetrics(ctrl)
		var logs bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logs, nil))
		reader := sdkmetric.NewManualReader()
		meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
		events, err := NewTripEvents(publisher, tripMetrics, "trip.events.v1", logger, meter)
		require.NoError(t, err)

		start := time.Date(2026, 8, 24, 15, 0, 0, 0, time.FixedZone("MSK", 3*3600))
		end := start.Add(time.Minute)
		trip := model.Trip{ID: uuid.New(), UserID: uuid.New(), DriverID: uuid.New(), Price: 1450, StartedAt: start, FinishedAt: &end}
		ctx := t.Context()
		tripMetrics.EXPECT().Completed(ctx, trip)
		publisher.EXPECT().Publish(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, record *kgo.Record) error {
			require.Equal(t, "trip.events.v1", record.Topic)
			require.Equal(t, trip.ID.String(), string(record.Key))
			carrier := headers{record}
			require.Equal(t, "application/json", carrier.Get("content-type"))
			require.Equal(t, "trip.completed", carrier.Get("event_type"))

			var body completedEvent
			require.NoError(t, json.Unmarshal(record.Value, &body))
			require.NotEqual(t, uuid.Nil(), body.ID)
			require.Equal(t, body.ID.String(), carrier.Get("event_id"))
			require.Equal(t, body.Type, carrier.Get("event_type"))
			require.Equal(t, trip.ID, body.TripID)
			require.Equal(t, trip.UserID, body.UserID)
			require.Equal(t, trip.DriverID, body.DriverID)
			require.Equal(t, int64(trip.Price), body.Price)
			require.Equal(t, start.UTC(), body.StartedAt)
			require.Equal(t, end.UTC(), body.FinishedAt)
			require.False(t, body.OccurredAt.IsZero())
			return failure
		})
		events.Completed(ctx, trip)
		result := "ok"
		if failure != nil {
			result = "error"
			require.Contains(t, logs.String(), "publish trip completed event failed")
		}
		var collected metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(ctx, &collected))
		require.Len(t, collected.ScopeMetrics, 1)
		require.Len(t, collected.ScopeMetrics[0].Metrics, 1)
		instrument := collected.ScopeMetrics[0].Metrics[0]
		require.Equal(t, "tripgo.events.published", instrument.Name)
		points := instrument.Data.(metricdata.Sum[int64]).DataPoints
		require.Len(t, points, 1)
		require.EqualValues(t, 1, points[0].Value)
		label, ok := points[0].Attributes.Value("result")
		require.True(t, ok)
		require.Equal(t, result, label.AsString())
	}
}
