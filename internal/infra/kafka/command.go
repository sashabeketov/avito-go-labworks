package kafka

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/sashabeketov/avito-go-labworks/internal/consumer/tripcommands"
	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
)

func (c *Consumer) process(ctx context.Context, record *kgo.Record) error {
	ctx = c.propagator.Extract(ctx, headers{record})
	ctx, span := c.tracer.Start(ctx, "consume", trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(
		attribute.String("messaging.system", "kafka"),
		attribute.String("messaging.destination.name", record.Topic),
		attribute.Int64("messaging.kafka.offset", record.Offset),
		attribute.Int("messaging.destination.partition.id", int(record.Partition)),
	))
	defer span.End()

	commandCtx, cancel := context.WithTimeout(ctx, c.cfg.CommandTimeout)
	duplicate, err := c.handle(commandCtx, record.Key, record.Value)
	cancel()
	result := "ok"
	switch {
	case err != nil:
		if stopped(ctx, err) {
			return err
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "process Kafka command")
		if err := c.sendDLQ(ctx, record, err); err != nil {
			span.RecordError(err)
			return err
		}
		result = "dlq"
	case duplicate:
		result = "duplicate"
	}
	c.consumed.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	return nil
}

func (c *Consumer) handle(ctx context.Context, key, body []byte) (duplicate bool, err error) {
	defer func() {
		if value := recover(); value != nil {
			err = fmt.Errorf("command handler panic: %v\n%s", value, debug.Stack())
		}
	}()
	return c.handler.Handle(ctx, key, body)
}

func (c *Consumer) sendDLQ(ctx context.Context, original *kgo.Record, cause error) error {
	reason := "processing_error"
	if errors.Is(cause, tripcommands.ErrInvalidCommand) || errors.Is(cause, trip.ErrInvalidTrip) {
		reason = "invalid_message"
	}

	record := &kgo.Record{Topic: c.cfg.DLQTopic, Key: original.Key, Value: original.Value}
	record.Headers = append(record.Headers, original.Headers...)
	carrier := headers{record}
	carrier.Set("dlq.reason", reason)
	carrier.Set("dlq.error", cause.Error())
	carrier.Set("dlq.original_topic", original.Topic)
	carrier.Set("dlq.original_partition", strconv.FormatInt(int64(original.Partition), 10))
	carrier.Set("dlq.original_offset", strconv.FormatInt(original.Offset, 10))
	carrier.Set("dlq.occurred_at", time.Now().UTC().Format(time.RFC3339Nano))

	fields := []any{"topic", original.Topic, "partition", original.Partition, "offset", original.Offset, "reason", reason}
	if err := c.publisher.Publish(ctx, record); err != nil {
		c.logger.ErrorContext(ctx, "Kafka command DLQ publish failed", append(fields, "error", err)...)
		return fmt.Errorf("send command to DLQ: %w", err)
	}
	c.logger.ErrorContext(ctx, "Kafka command sent to DLQ", append(fields, "error", cause)...)
	return nil
}
