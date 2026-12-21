package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
)

//go:generate go tool mockgen -source=consumer.go -destination=consumer_mocks_test.go -package=kafka
type commandHandler interface {
	Handle(ctx context.Context, key, body []byte) (duplicate bool, err error)
}

type commandClient interface {
	PollRecords(context.Context, int) kgo.Fetches
	CommitRecords(context.Context, ...*kgo.Record) error
	SetOffsets(map[string]map[int32]kgo.EpochOffset)
	AllowRebalance()
	LeaveGroupContext(context.Context) error
	CloseAllowingRebalance()
}

type Consumer struct {
	client     commandClient
	handler    commandHandler
	publisher  recordPublisher
	cfg        config.BrokerConfig
	logger     *slog.Logger
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	consumed   metric.Int64Counter
}

func NewConsumer(cfg config.BrokerConfig, handler commandHandler, publisher recordPublisher, logger *slog.Logger, sdk *telemetry.Telemetry) (*Consumer, error) {
	consumed, err := sdk.Meter("trip-service/kafka").Int64Counter("tripgo.commands.consumed", metric.WithUnit("{command}"))
	if err != nil {
		return nil, fmt.Errorf("create commands consumed counter: %w", err)
	}

	client, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...),
		kgo.DialTimeout(cfg.RequestTimeout), kgo.RequestTimeoutOverhead(cfg.RequestTimeout),
		kgo.ConsumeTopics(cfg.CommandsTopic), kgo.ConsumerGroup(cfg.Group),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Kafka consumer: %w", err)
	}
	return &Consumer{
		client: client, handler: handler, publisher: publisher, cfg: cfg, logger: logger,
		tracer: sdk.Tracer("trip-service/kafka"), propagator: sdk.Propagator, consumed: consumed,
	}, nil
}

// Run polls until pollCtx is canceled. workCtx stays alive during graceful
// shutdown so the current records can finish and their offsets can be committed.
func (c *Consumer) Run(pollCtx, workCtx context.Context) {
	for pollCtx.Err() == nil {
		fetches := c.client.PollRecords(pollCtx, c.cfg.PartitionWorkers)
		if fetches.IsClientClosed() {
			return
		}

		fetchFailed := false
		fetches.EachError(func(topic string, partition int32, err error) {
			if pollCtx.Err() == nil {
				fetchFailed = true
				c.logger.WarnContext(pollCtx, "fetch Kafka commands failed", "topic", topic, "partition", partition, "error", err)
			}
		})

		processFailed := c.processBatch(pollCtx, workCtx, fetches)
		c.client.AllowRebalance()
		if fetchFailed || processFailed {
			if !waitForBroker(pollCtx, c.cfg.RecoveryInterval) {
				return
			}
		}
	}
}

func (c *Consumer) Close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	err := c.client.LeaveGroupContext(ctx)
	c.client.CloseAllowingRebalance()
	if err != nil {
		return fmt.Errorf("leave Kafka consumer group: %w", err)
	}
	return nil
}

type partitionResult struct {
	committable *kgo.Record
	unprocessed *kgo.Record
	failed      bool
}

func (c *Consumer) processBatch(pollCtx, workCtx context.Context, fetches kgo.Fetches) bool {
	// A fetch may contain the same partition from multiple broker responses.
	// Keep one sequential lane for a partition for the entire poll.
	partitions := make(map[int32][]*kgo.Record)
	fetches.EachRecord(func(record *kgo.Record) {
		partitions[record.Partition] = append(partitions[record.Partition], record)
	})

	results := make(chan partitionResult, len(partitions))
	var group sync.WaitGroup
	for _, records := range partitions {
		group.Go(func() {
			results <- c.processPartition(pollCtx, workCtx, records)
		})
	}
	group.Wait()
	close(results)

	commits := make([]*kgo.Record, 0, len(partitions))
	rewind := make(map[int32]kgo.EpochOffset)
	failed := false
	for result := range results {
		if result.committable != nil {
			commits = append(commits, result.committable)
		}
		if result.unprocessed != nil {
			rewind[result.unprocessed.Partition] = offsetOf(result.unprocessed)
		}
		failed = failed || result.failed
	}

	if len(commits) > 0 {
		ctx, cancel := context.WithTimeout(workCtx, c.cfg.RequestTimeout)
		err := c.client.CommitRecords(ctx, commits...)
		cancel()
		if err != nil {
			c.logger.ErrorContext(workCtx, "commit Kafka command offsets failed", "error", err)
			for partition, records := range partitions {
				rewind[partition] = offsetOf(records[0])
			}
			failed = true
		}
	}
	if len(rewind) > 0 && pollCtx.Err() == nil {
		c.client.SetOffsets(map[string]map[int32]kgo.EpochOffset{c.cfg.CommandsTopic: rewind})
	}
	return failed
}

func (c *Consumer) processPartition(pollCtx, workCtx context.Context, records []*kgo.Record) partitionResult {
	var result partitionResult
	for _, record := range records {
		if pollCtx.Err() != nil {
			result.unprocessed = record
			break
		}
		if err := c.process(workCtx, record); err != nil {
			result.unprocessed = record
			result.failed = true
			break
		}
		result.committable = record
	}
	return result
}

func offsetOf(record *kgo.Record) kgo.EpochOffset {
	return kgo.EpochOffset{Epoch: record.LeaderEpoch, Offset: record.Offset}
}

func waitForBroker(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func stopped(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, ctx.Err())
}
