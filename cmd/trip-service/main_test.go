package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestShutdownBudgetBoundsStuckDependency(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	release, closed := make(chan struct{}), make(chan struct{})
	err := shutdownWithin(ctx, func() error {
		defer close(closed)
		cancel()
		<-release
		return nil
	})
	close(release)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "SHUTDOWN_TIMEOUT")
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("shutdown cleanup did not exit after the dependency was released")
	}
}
