package middleware

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/felixge/httpsnoop"
	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/sashabeketov/avito-go-labworks/internal/http/domainerror"
)

func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response := responseStatus{}
			writer := response.wrap(w)
			defer func() {
				if value := recover(); value != nil {
					recoverResponse(writer, r, &response, value)
					logger.ErrorContext(r.Context(), "panic recovered", "panic", fmt.Sprint(value), "stack", string(debug.Stack()))
				}
			}()
			next.ServeHTTP(writer, r)
		})
	}
}

// responseStatus remembers the first final status, including an implicit 200.
type responseStatus struct{ code int }

func (s *responseStatus) record(code int) {
	if s.code == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		s.code = code
	}
}

func (s *responseStatus) wrap(w http.ResponseWriter) http.ResponseWriter {
	return httpsnoop.Wrap(w, httpsnoop.Hooks{
		WriteHeader: func(next httpsnoop.WriteHeaderFunc) httpsnoop.WriteHeaderFunc {
			return func(code int) {
				next(code)
				s.record(code)
			}
		},
		Write: func(next httpsnoop.WriteFunc) httpsnoop.WriteFunc {
			return func(data []byte) (int, error) {
				s.record(http.StatusOK)
				return next(data)
			}
		},
		ReadFrom: func(next httpsnoop.ReadFromFunc) httpsnoop.ReadFromFunc {
			return func(r io.Reader) (int64, error) {
				n, err := next(r)
				if n > 0 {
					s.record(http.StatusOK)
				}
				return n, err
			}
		},
		Flush: func(next httpsnoop.FlushFunc) httpsnoop.FlushFunc {
			return func() {
				s.record(http.StatusOK)
				next()
			}
		},
	})
}

func recoverResponse(w http.ResponseWriter, r *http.Request, response *responseStatus, value any) {
	span := trace.SpanFromContext(r.Context())
	span.RecordError(fmt.Errorf("panic: %v", value))
	span.SetStatus(codes.Error, "panic")
	span.SetAttributes(attribute.String("error.type", "panic"))
	if response.code == 0 {
		// The handler may have prepared headers before panicking.
		w.Header().Del("Content-Length")
		domainerror.WriteInternalError(w, r)
	}
}

func Tracing(
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	propagator propagation.TextMapPropagator,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				span := trace.SpanFromContext(r.Context())
				if route := routePattern(r); route != "" {
					r.Pattern = route
					span.SetName(r.Method + " " + route)
					span.SetAttributes(attribute.String("http.route", route))
				}
			}()
			next.ServeHTTP(w, r)
		})
		return otelhttp.NewHandler(wrapped, "HTTP",
			otelhttp.WithTracerProvider(tracerProvider),
			otelhttp.WithMeterProvider(meterProvider),
			otelhttp.WithPropagators(propagator),
		)
	}
}

func Logging(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := time.Now()
			response := responseStatus{}
			writer := response.wrap(w)
			defer func() {
				// Handle the request panic before otelhttp finalizes its span and metrics.
				value := recover()
				var panicAttrs []any
				if value != nil {
					panicAttrs = []any{"panic", fmt.Sprint(value), "stack", string(debug.Stack())}
					recoverResponse(writer, r, &response, value)
				}
				status := response.code
				if status == 0 {
					status = http.StatusOK
				}
				attrs := []any{
					"method", r.Method,
					"route", routePattern(r),
					"status", status,
					"duration_ms", time.Since(started).Milliseconds(),
				}
				if value != nil || status >= http.StatusInternalServerError {
					logger.ErrorContext(r.Context(), "request handled", append(attrs, panicAttrs...)...)
				} else {
					logger.InfoContext(r.Context(), "request handled", attrs...)
				}
			}()
			next.ServeHTTP(writer, r)
		})
	}
}

func Metrics(meter metric.Meter, router *chi.Mux) (func(http.Handler) http.Handler, error) {
	active, err := meter.Int64UpDownCounter("http.server.active_requests", metric.WithUnit("{request}"))
	if err != nil {
		return nil, fmt.Errorf("create active requests metric: %w", err)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route := matchPattern(router, r)
			attrs := metric.WithAttributes(
				attribute.String("http.request.method", r.Method),
				attribute.String("http.route", route),
			)
			active.Add(r.Context(), 1, attrs)
			defer active.Add(r.Context(), -1, attrs)
			next.ServeHTTP(w, r)
		})
	}, nil
}

func routePattern(r *http.Request) string {
	if route := chi.RouteContext(r.Context()); route != nil {
		if pattern := route.RoutePattern(); pattern != "" {
			return pattern
		}
	}
	return "unmatched"
}

func matchPattern(router *chi.Mux, r *http.Request) string {
	ctx := chi.NewRouteContext()
	if router.Match(ctx, r.Method, r.URL.Path) {
		return ctx.RoutePattern()
	}
	return "unmatched"
}
