package kafka

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/consumer/tripcommands"
)

func newTestConsumer(t *testing.T) (*Consumer, *MockcommandClient, *MockcommandHandler, *MockrecordPublisher) {
	ctrl := gomock.NewController(t)
	client, handler, publisher := NewMockcommandClient(ctrl), NewMockcommandHandler(ctrl), NewMockrecordPublisher(ctrl)
	counter, err := noop.NewMeterProvider().Meter("test").Int64Counter("test.commands")
	require.NoError(t, err)
	return &Consumer{
		client: client, handler: handler, publisher: publisher, cfg: config.BrokerConfig{
			CommandsTopic: "trip.commands.v1", DLQTopic: "trip.commands.v1.dlq",
			PartitionWorkers: 4, RequestTimeout: time.Second, CommandTimeout: time.Second,
		},
		logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		tracer: tracenoop.NewTracerProvider().Tracer("test"), propagator: propagation.TraceContext{}, consumed: counter,
	}, client, handler, publisher
}

func TestPoisonRecordGoesToDLQBeforeNextOffset(t *testing.T) {
	c, client, handler, publisher := newTestConsumer(t)
	bad := &kgo.Record{
		Topic: c.cfg.CommandsTopic, Partition: 2, Offset: 9, Key: []byte("driver"), Value: []byte("not JSON"),
		Headers: []kgo.RecordHeader{
			{Key: "content-type", Value: []byte("application/json")},
			{Key: "DLQ.reason", Value: []byte("spoofed")},
		},
	}
	next := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 2, Offset: 10, Value: []byte("next")}
	first := handler.EXPECT().Handle(gomock.Any(), bad.Key, bad.Value).Return(false, tripcommands.ErrInvalidCommand)
	deadLetter := publisher.EXPECT().Publish(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, record *kgo.Record) error {
		info := headers{record}
		require.Equal(t, c.cfg.DLQTopic, record.Topic)
		require.Equal(t, bad.Key, record.Key)
		require.Equal(t, bad.Value, record.Value)
		require.Equal(t, "application/json", info.Get("content-type"))
		require.Equal(t, "invalid_message", info.Get("dlq.reason"))
		require.Len(t, record.Headers, 7)
		require.Equal(t, "spoofed", (headers{bad}).Get("dlq.reason"))
		require.Equal(t, tripcommands.ErrInvalidCommand.Error(), info.Get("dlq.error"))
		require.Equal(t, bad.Topic, info.Get("dlq.original_topic"))
		require.Equal(t, "2", info.Get("dlq.original_partition"))
		require.Equal(t, "9", info.Get("dlq.original_offset"))
		_, err := time.Parse(time.RFC3339Nano, info.Get("dlq.occurred_at"))
		require.NoError(t, err)
		return nil
	}).After(first)
	handleNext := handler.EXPECT().Handle(gomock.Any(), next.Key, next.Value).Return(false, nil).After(deadLetter)
	client.EXPECT().CommitRecords(gomock.Any(), next).Return(nil).After(handleNext)

	require.False(t, c.processBatch(t.Context(), t.Context(), fetch(bad, next)))
}

func TestDLQFailureRewindsOnlyAffectedPartition(t *testing.T) {
	c, client, handler, publisher := newTestConsumer(t)
	bad := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 2, Offset: 9, Value: []byte("bad")}
	next := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 2, Offset: 10, Value: []byte("next")}
	independent := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 3, Offset: 2, Value: []byte("independent")}
	handler.EXPECT().Handle(gomock.Any(), bad.Key, bad.Value).Return(false, errors.New("cannot process"))
	publisher.EXPECT().Publish(gomock.Any(), gomock.Any()).Return(errors.New("cannot reach DLQ"))
	handler.EXPECT().Handle(gomock.Any(), independent.Key, independent.Value).Return(true, nil)
	commit := client.EXPECT().CommitRecords(gomock.Any(), independent).Return(nil)
	client.EXPECT().SetOffsets(map[string]map[int32]kgo.EpochOffset{bad.Topic: {2: offsetOf(bad)}}).After(commit)

	require.True(t, c.processBatch(t.Context(), t.Context(), fetch(bad, next, independent)))
}

func TestCommandsInDifferentPartitionsRunConcurrently(t *testing.T) {
	c, client, handler, _ := newTestConsumer(t)
	first := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 0, Offset: 3, Value: []byte("first")}
	other := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 1, Offset: 2, Value: []byte("other")}
	firstStarted, otherProcessed := make(chan struct{}), make(chan struct{})
	handler.EXPECT().Handle(gomock.Any(), first.Key, first.Value).DoAndReturn(func(ctx context.Context, _, _ []byte) (bool, error) {
		close(firstStarted)
		select {
		case <-otherProcessed:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	handler.EXPECT().Handle(gomock.Any(), other.Key, other.Value).DoAndReturn(func(ctx context.Context, _, _ []byte) (bool, error) {
		select {
		case <-firstStarted:
			close(otherProcessed)
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	// The order across partitions is intentionally unspecified.
	client.EXPECT().CommitRecords(gomock.Any(), gomock.InAnyOrder([]*kgo.Record{first, other})).Return(nil)
	require.False(t, c.processBatch(t.Context(), t.Context(), fetch(first, other)))
}

func TestCommitFailureRewindsUnconfirmedBatch(t *testing.T) {
	c, client, handler, _ := newTestConsumer(t)
	record := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 0, Offset: 4, Value: []byte("valid")}
	handler.EXPECT().Handle(gomock.Any(), record.Key, record.Value).Return(false, nil)
	commit := client.EXPECT().CommitRecords(gomock.Any(), record).Return(errors.New("broker disconnected"))
	client.EXPECT().SetOffsets(map[string]map[int32]kgo.EpochOffset{record.Topic: {0: offsetOf(record)}}).After(commit)

	require.True(t, c.processBatch(t.Context(), t.Context(), fetch(record)))
}

func TestShutdownFinishesCurrentRecordWithoutStartingNextOne(t *testing.T) {
	c, client, handler, _ := newTestConsumer(t)
	pollCtx, stopPolling := context.WithCancel(t.Context())
	defer stopPolling()
	first := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 0, Offset: 1, Value: []byte("current")}
	next := &kgo.Record{Topic: c.cfg.CommandsTopic, Partition: 0, Offset: 2, Value: []byte("later")}
	handler.EXPECT().Handle(gomock.Any(), first.Key, first.Value).DoAndReturn(func(ctx context.Context, _, _ []byte) (bool, error) {
		stopPolling()
		return false, ctx.Err()
	})
	client.EXPECT().PollRecords(pollCtx, c.cfg.PartitionWorkers).Return(fetch(first, next))
	commit := client.EXPECT().CommitRecords(gomock.Any(), first).Return(nil)
	client.EXPECT().AllowRebalance().After(commit)

	c.Run(pollCtx, t.Context())
}

func fetch(records ...*kgo.Record) kgo.Fetches {
	topic := kgo.FetchTopic{Topic: records[0].Topic}
	for _, record := range records {
		topic.Partitions = append(topic.Partitions, kgo.FetchPartition{Partition: record.Partition, Records: []*kgo.Record{record}})
	}
	return kgo.Fetches{{Topics: []kgo.FetchTopic{topic}}}
}
