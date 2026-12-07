package rpcmap

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	"github.com/sashabeketov/avito-go-labworks/internal/grpc/transport"
)

func Error(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, trip.ErrInvalidTrip):
		var validation *trip.ValidationError
		if errors.As(err, &validation) {
			return status.Error(codes.InvalidArgument, validation.Error())
		}
		return status.Error(codes.InvalidArgument, "invalid trip request")
	case errors.Is(err, trip.ErrTripNotFound):
		return status.Error(codes.NotFound, "trip not found")
	case errors.Is(err, trip.ErrTripAlreadyCompleted):
		return status.Error(codes.FailedPrecondition, "trip already completed")
	case errors.Is(err, trip.ErrDriverHasActiveTrip):
		return status.Error(codes.AlreadyExists, "driver already has an active trip")
	case errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "request canceled")
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "request deadline exceeded")
	default:
		return transport.Internal(err)
	}
}
