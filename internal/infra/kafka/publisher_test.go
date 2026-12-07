package kafka

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/mock/gomock"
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
