package rpcmap

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRequestAndDatabaseDeadlinesUseDifferentCodes(t *testing.T) {
	downstream := fmt.Errorf("PostgreSQL query: %w", context.DeadlineExceeded)
	internal := Error(t.Context(), downstream)
	require.Equal(t, codes.Internal, status.Code(internal))
	require.Equal(t, "internal server error", status.Convert(internal).Message())
	require.ErrorIs(t, internal, context.DeadlineExceeded)

	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	require.Equal(t, codes.DeadlineExceeded, status.Code(Error(ctx, downstream)))
}
