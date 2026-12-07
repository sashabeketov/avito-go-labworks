package transport

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sashabeketov/avito-go-labworks/internal/infra/telemetry"
)

func ServerOptions(logger *slog.Logger, sdk *telemetry.Telemetry) ([]grpc.ServerOption, error) {
	duration, err := sdk.Meter("trip-service/grpc").Float64Histogram("rpc.server.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("create gRPC server duration histogram: %w", err)
	}

	return []grpc.ServerOption{
		grpc.StatsHandler(otelgrpc.NewServerHandler(
			otelgrpc.WithTracerProvider(sdk.TracerProvider),
			otelgrpc.WithPropagators(sdk.Propagator),
			otelgrpc.WithMeterProvider(noop.NewMeterProvider()),
		)),
		grpc.ChainUnaryInterceptor(
			func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (response any, err error) {
				defer observe(ctx, logger, duration, info.FullMethod, &err)()
				defer recoverRPC(&err)
				return handler(ctx, req)
			},
		),
		grpc.ChainStreamInterceptor(
			func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
				defer observe(stream.Context(), logger, duration, info.FullMethod, &err)()
				defer recoverRPC(&err)
				return handler(srv, stream)
			},
		),
	}, nil
}

func observe(ctx context.Context, logger *slog.Logger, duration metric.Float64Histogram, method string, err *error) func() {
	start := time.Now()
	return func() {
		code := status.Code(*err)
		elapsed := time.Since(start)
		duration.Record(ctx, elapsed.Seconds(), RPCLabels(method, code))
		fields := []any{"rpc.method", method, "rpc.grpc.status_code", code.String(), "duration", elapsed}
		if code == codes.Internal {
			logger.ErrorContext(ctx, "gRPC request handled", append(fields, "error", *err)...)
			return
		}
		logger.InfoContext(ctx, "gRPC request handled", fields...)
	}
}

func recoverRPC(err *error) {
	if value := recover(); value != nil {
		*err = Internal(fmt.Errorf("panic: %v\n%s", value, debug.Stack()))
	}
}

func RPCLabels(method string, code codes.Code) metric.MeasurementOption {
	return metric.WithAttributes(
		attribute.String("rpc.method", method),
		attribute.Int("rpc.grpc.status_code", int(code)),
	)
}

type internalError struct {
	cause error
}

func Internal(cause error) error {
	return &internalError{cause: cause}
}

func (e *internalError) Error() string { return e.cause.Error() }
func (e *internalError) Unwrap() error { return e.cause }
func (e *internalError) GRPCStatus() *status.Status {
	return status.New(codes.Internal, "internal server error")
}
