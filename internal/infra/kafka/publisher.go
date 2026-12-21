package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/resilience"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
)

type Publisher struct {
	client         *kgo.Client
	timeout        time.Duration
	attemptTimeout time.Duration
	retry          *resilience.Retry
	tracer         trace.Tracer
	propagator     propagation.TextMapPropagator
	duration       metric.Float64Histogram
}

func NewPublisher(cfg config.BrokerConfig, sdk *telemetry.Telemetry, retry *resilience.Retry, attemptTimeout time.Duration) (*Publisher, error) {
	if cfg.RequestTimeout <= 0 || attemptTimeout <= 0 || retry == nil {
		return nil, errors.New("kafka publisher requires positive timeouts and retry policy")
	}
	duration, err := sdk.Meter("trip-service/kafka").Float64Histogram("messaging.publish.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create Kafka publish duration histogram: %w", err)
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...),
		kgo.DialTimeout(cfg.RequestTimeout), kgo.RequestTimeoutOverhead(cfg.RequestTimeout),
		kgo.ProduceRequestTimeout(attemptTimeout), kgo.RecordDeliveryTimeout(attemptTimeout), kgo.RecordRetries(0),
		kgo.RequiredAcks(kgo.AllISRAcks()),
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Kafka publisher: %w", err)
	}
	return &Publisher{
		client: client, timeout: cfg.RequestTimeout, attemptTimeout: attemptTimeout, retry: retry, tracer: sdk.Tracer("trip-service/kafka"),
		propagator: sdk.Propagator, duration: duration,
	}, nil
}

func (p *Publisher) Publish(ctx context.Context, record *kgo.Record) error {
	return p.publish(ctx, p.client, record)
}

func (p *Publisher) publish(ctx context.Context, producer recordProducer, record *kgo.Record) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	destination := attribute.String("messaging.destination.name", record.Topic)
	ctx, span := p.tracer.Start(ctx, "publish", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(destination, attribute.String("messaging.system", "kafka")))
	defer span.End()

	start := time.Now()
	err := p.retry.Do(ctx, "kafka.publish", func(ctx context.Context) (resilience.Decision, error) {
		attemptCtx, cancel := context.WithTimeout(ctx, p.attemptTimeout)
		defer cancel()

		// franz-go may still own a record after our acknowledgement deadline.
		// Each attempt has its own record, with the original event ID and key.
		attempt := copyRecord(record)
		p.propagator.Inject(ctx, headers{attempt})
		err := publishAndWait(attemptCtx, producer, attempt)
		return resilience.Decision{Retry: retryablePublish(err)}, err
	})
	p.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(destination))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish Kafka record")
		return fmt.Errorf("publish to %s: %w", record.Topic, err)
	}
	return nil
}

func copyRecord(record *kgo.Record) *kgo.Record {
	copy := &kgo.Record{
		Topic: record.Topic, Partition: record.Partition, Timestamp: record.Timestamp,
		Key: bytes.Clone(record.Key), Value: bytes.Clone(record.Value),
		Headers: make([]kgo.RecordHeader, 0, len(record.Headers)),
	}
	for _, header := range record.Headers {
		copy.Headers = append(copy.Headers, kgo.RecordHeader{Key: header.Key, Value: bytes.Clone(header.Value)})
	}
	return copy
}

func retryablePublish(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var networkErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, kgo.ErrRecordTimeout) ||
		errors.Is(err, kgo.ErrMaxBuffered) || kerr.IsRetriable(err) ||
		(errors.As(err, &networkErr) && networkErr.Timeout())
}

//go:generate go tool mockgen -source=publisher.go -destination=publisher_mocks_test.go -package=kafka
type recordProducer interface {
	Produce(context.Context, *kgo.Record, func(*kgo.Record, error))
}

func publishAndWait(ctx context.Context, producer recordProducer, record *kgo.Record) error {
	ack := make(chan error, 1)
	producer.Produce(ctx, record, func(_ *kgo.Record, err error) { ack <- err })
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		// If the response is already available, prefer it to a concurrent deadline.
		select {
		case err := <-ack:
			return err
		default:
			return ctx.Err()
		}
	}
}

func (p *Publisher) Close() {
	p.client.Close()
}
