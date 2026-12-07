package kafka

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
)

type Publisher struct {
	client     *kgo.Client
	timeout    time.Duration
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	duration   metric.Float64Histogram
}

func NewPublisher(cfg config.BrokerConfig, sdk *telemetry.Telemetry) (*Publisher, error) {
	duration, err := sdk.Meter("trip-service/kafka").Float64Histogram("messaging.publish.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create Kafka publish duration histogram: %w", err)
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...),
		kgo.DialTimeout(cfg.RequestTimeout), kgo.RequestTimeoutOverhead(cfg.RequestTimeout),
		kgo.ProduceRequestTimeout(cfg.RequestTimeout), kgo.RecordDeliveryTimeout(cfg.RequestTimeout), kgo.RecordRetries(0),
		kgo.RequiredAcks(kgo.AllISRAcks()),
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Kafka publisher: %w", err)
	}
	return &Publisher{
		client: client, timeout: cfg.RequestTimeout, tracer: sdk.Tracer("trip-service/kafka"),
		propagator: sdk.Propagator, duration: duration,
	}, nil
}

func (p *Publisher) Publish(ctx context.Context, record *kgo.Record) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	destination := attribute.String("messaging.destination.name", record.Topic)
	ctx, span := p.tracer.Start(ctx, "publish", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(destination, attribute.String("messaging.system", "kafka")))
	defer span.End()
	p.propagator.Inject(ctx, headers{record})

	start := time.Now()
	err := publishAndWait(ctx, p.client, record)
	p.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(destination))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish Kafka record")
		return fmt.Errorf("publish to %s: %w", record.Topic, err)
	}
	return nil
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
