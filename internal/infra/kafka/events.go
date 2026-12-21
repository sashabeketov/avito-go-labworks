package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

//go:generate go tool mockgen -source=events.go -destination=mocks_test.go -package=kafka
type recordPublisher interface {
	Publish(context.Context, *kgo.Record) error
}

type tripMetrics interface {
	Completed(context.Context, model.Trip)
}

type TripEvents struct {
	publisher recordPublisher
	metrics   tripMetrics
	logger    *slog.Logger
	topic     string
	published metric.Int64Counter
}

func NewTripEvents(publisher recordPublisher, metrics tripMetrics, topic string, logger *slog.Logger, meter metric.Meter) (*TripEvents, error) {
	published, err := meter.Int64Counter("tripgo.events.published", metric.WithUnit("{event}"))
	if err != nil {
		return nil, fmt.Errorf("create events published counter: %w", err)
	}
	return &TripEvents{publisher: publisher, metrics: metrics, logger: logger, topic: topic, published: published}, nil
}

type completedEvent struct {
	ID         uuid.UUID `json:"event_id"`
	Type       string    `json:"event_type"`
	TripID     uuid.UUID `json:"trip_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	Price      int64     `json:"price"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OccurredAt time.Time `json:"occurred_at"`
}

func (e *TripEvents) Completed(ctx context.Context, trip model.Trip) {
	e.metrics.Completed(ctx, trip)

	const eventType = "trip.completed"
	eventID := uuid.New()
	result := "ok"
	if err := e.publishCompleted(ctx, eventID, eventType, trip); err != nil {
		result = "error"
		e.logger.ErrorContext(ctx, "publish trip completed event failed", "event_id", eventID, "trip_id", trip.ID, "error", err)
	}
	e.published.Add(ctx, 1, metric.WithAttributes(
		attribute.String("event_type", eventType), attribute.String("result", result),
	))
}

func (e *TripEvents) publishCompleted(ctx context.Context, id uuid.UUID, eventType string, trip model.Trip) error {
	if trip.FinishedAt == nil {
		return fmt.Errorf("finished trip %s has no finished_at", trip.ID)
	}
	body, err := json.Marshal(completedEvent{
		ID: id, Type: eventType, TripID: trip.ID, UserID: trip.UserID, DriverID: trip.DriverID,
		Price: int64(trip.Price), StartedAt: trip.StartedAt.UTC(), FinishedAt: trip.FinishedAt.UTC(),
		OccurredAt: time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("encode trip completed event: %w", err)
	}
	return e.publisher.Publish(ctx, &kgo.Record{
		Topic: e.topic, Key: []byte(trip.ID.String()), Value: body,
		Headers: []kgo.RecordHeader{
			{Key: "event_type", Value: []byte(eventType)},
			{Key: "event_id", Value: []byte(id.String())},
			{Key: "content-type", Value: []byte("application/json")},
		},
	})
}
