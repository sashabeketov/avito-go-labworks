package kafka

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/infra/clock"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/resilience"
)

func TestPublishDoesNotWaitPastContextForInFlightAck(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	producer := NewMockrecordProducer(gomock.NewController(t))
	record := &kgo.Record{Topic: "trip.events.v1"}
	var ack func(*kgo.Record, error)
	producer.EXPECT().Produce(ctx, record, gomock.Any()).Do(func(_ context.Context, _ *kgo.Record, complete func(*kgo.Record, error)) {
		ack = complete
		cancel()
	})

	require.ErrorIs(t, publishAndWait(ctx, producer, record), context.Canceled)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ack(record, nil)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("late ack blocked producer callback")
	}
}

func TestPublisherRetriesWithSameEventIDAndIndependentRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		producer := NewMockrecordProducer(gomock.NewController(t))
		meter := noop.NewMeterProvider().Meter("test")
		duration, err := meter.Float64Histogram("messaging.publish.duration")
		require.NoError(t, err)
		retry, err := resilience.NewRetry(resilience.RetryConfig{
			MaxAttempts: 2, Initial: 100 * time.Millisecond, Max: time.Second, Multiplier: 2, Jitter: 0.2,
		}, clock.System{}, func() float64 { return 0.5 }, meter)
		require.NoError(t, err)
		publisher := &Publisher{
			timeout: time.Second, attemptTimeout: 250 * time.Millisecond, retry: retry,
			tracer: sdktrace.NewTracerProvider().Tracer("test"), propagator: propagation.TraceContext{}, duration: duration,
		}
		record := &kgo.Record{
			Topic: "trip.events.v1", Key: []byte("trip-id"), Value: []byte("payload"),
			Headers: []kgo.RecordHeader{{Key: "event_id", Value: []byte("event-id")}},
		}
		var first *kgo.Record
		gomock.InOrder(
			producer.EXPECT().Produce(gomock.Any(), gomock.Any(), gomock.Any()).
				Do(func(_ context.Context, attempt *kgo.Record, complete func(*kgo.Record, error)) {
					first = attempt
					complete(attempt, kerr.NotLeaderForPartition)
				}),
			producer.EXPECT().Produce(gomock.Any(), gomock.Any(), gomock.Any()).
				Do(func(_ context.Context, attempt *kgo.Record, complete func(*kgo.Record, error)) {
					require.NotSame(t, first, attempt)
					require.Equal(t, first.Key, attempt.Key)
					require.Equal(t, first.Value, attempt.Value)
					require.Equal(t, "event-id", (headers{attempt}).Get("event_id"))
					require.NotEmpty(t, (headers{attempt}).Get("traceparent"))
					require.Equal(t, (headers{first}).Get("traceparent"), (headers{attempt}).Get("traceparent"))
					complete(attempt, nil)
				}),
		)
		require.NoError(t, publisher.publish(t.Context(), producer, record))
		require.Len(t, record.Headers, 1)
	})
}

func TestKafkaPublishRetryClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "leader moved", err: kerr.NotLeaderForPartition, want: true},
		{name: "timeout", err: context.DeadlineExceeded, want: true},
		{name: "record timeout", err: kgo.ErrRecordTimeout, want: true},
		{name: "invalid topic", err: kerr.InvalidTopicException},
		{name: "message too large", err: kerr.MessageTooLarge},
		{name: "canceled", err: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, retryablePublish(tt.err))
		})
	}
}
