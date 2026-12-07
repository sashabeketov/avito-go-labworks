package kafka

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"go.opentelemetry.io/otel/metric"

	"github.com/sashabeketov/avito-go-labworks/internal/config"
)

type LagMonitor struct {
	client *kadm.Client
	gauge  metric.Int64Gauge
	cfg    config.BrokerConfig
	logger *slog.Logger
}

func NewLagMonitor(publisher *Publisher, cfg config.BrokerConfig, meter metric.Meter, logger *slog.Logger) (*LagMonitor, error) {
	gauge, err := meter.Int64Gauge("tripgo.consumer.lag", metric.WithUnit("{message}"))
	if err != nil {
		return nil, fmt.Errorf("create consumer lag gauge: %w", err)
	}
	return &LagMonitor{client: kadm.NewClient(publisher.client), gauge: gauge, cfg: cfg, logger: logger}, nil
}

func (m *LagMonitor) Run(ctx context.Context) {
	ticker := time.NewTicker(m.cfg.LagInterval)
	defer ticker.Stop()

	for ctx.Err() == nil {
		queryCtx, cancel := context.WithTimeout(ctx, m.cfg.RequestTimeout)
		lag, err := m.read(queryCtx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				m.logger.DebugContext(ctx, "read Kafka group lag failed", "error", err)
			}
		} else {
			m.gauge.Record(ctx, lag)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *LagMonitor) read(ctx context.Context) (int64, error) {
	groups, err := m.client.Lag(ctx, m.cfg.Group)
	if err != nil {
		return 0, fmt.Errorf("query consumer group lag: %w", err)
	}
	group, ok := groups[m.cfg.Group]
	if !ok {
		return 0, fmt.Errorf("lag for Kafka group %s unavailable", m.cfg.Group)
	}
	if err := group.Error(); err != nil {
		return 0, fmt.Errorf("read consumer group lag: %w", err)
	}
	partitions := group.Lag[m.cfg.CommandsTopic]
	if len(partitions) == 0 {
		return 0, fmt.Errorf("no lag sample for Kafka topic %s", m.cfg.CommandsTopic)
	}
	var lag int64
	for _, partition := range partitions {
		if partition.Err != nil {
			return 0, fmt.Errorf("read Kafka partition lag: %w", partition.Err)
		}
		lag += partition.Lag
	}
	return lag, nil
}
