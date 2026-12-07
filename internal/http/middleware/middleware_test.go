package middleware_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	api "github.com/sashabeketov/avito-go-labworks/internal/generated"
	"github.com/sashabeketov/avito-go-labworks/internal/http/middleware"
)

func TestLoggingUsesRouteTemplateAndResponseLevel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		level  string
	}{
		{name: "client error", status: http.StatusNotFound, level: "INFO"},
		{name: "server error", status: http.StatusInternalServerError, level: "ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			router := chi.NewRouter()
			router.Use(middleware.Logging(logger))
			router.Get("/trips/{tripId}", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			})
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/trips/123", nil))

			var record map[string]any
			require.NoError(t, json.Unmarshal(output.Bytes(), &record))
			require.Equal(t, tc.level, record["level"])
			require.Equal(t, "/trips/{tripId}", record["route"])
			require.EqualValues(t, tc.status, record["status"])
			require.Equal(t, "request handled", record["msg"])
		})
	}
}

func TestRecoverReturnsInternalProblem(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := middleware.Recover(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("test panic")
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/panic", nil))

	require.Equal(t, http.StatusInternalServerError, response.Code)
	var problem api.Problem
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &problem))
	require.Equal(t, "internal_error", problem.Code)
	require.NotContains(t, response.Body.String(), "test panic")
}

type contextHandler struct {
	slog.Handler
	spans *[]trace.SpanContext
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	*h.spans = append(*h.spans, trace.SpanContextFromContext(ctx))
	return h.Handler.Handle(ctx, record)
}

func TestRecoveredPanicIsLoggedAndMeasuredOnce(t *testing.T) {
	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() {
		require.NoError(t, tp.Shutdown(context.Background()))
		require.NoError(t, mp.Shutdown(context.Background()))
	})
	var output bytes.Buffer
	var loggedSpans []trace.SpanContext
	logger := slog.New(contextHandler{slog.NewJSONHandler(&output, nil), &loggedSpans})

	router := chi.NewRouter()
	metrics, err := middleware.Metrics(mp.Meter("test"), router)
	require.NoError(t, err)
	router.Use(middleware.Recover(logger), middleware.Tracing(tp, mp, propagation.TraceContext{}), middleware.Logging(logger), metrics)
	router.Get("/trips/{tripId}", func(w http.ResponseWriter, r *http.Request) {
		if chi.URLParam(r, "tripId") == "panic" {
			panic("test panic")
		}
		w.WriteHeader(http.StatusOK)
	})
	for _, step := range []struct {
		id   string
		code int
	}{{"first", http.StatusOK}, {"panic", http.StatusInternalServerError}, {"last", http.StatusOK}} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/trips/"+step.id, nil))
		require.Equal(t, step.code, response.Code)
		if step.code == http.StatusInternalServerError {
			require.Equal(t, "application/problem+json", response.Header().Get("Content-Type"))
			require.Contains(t, response.Body.String(), "internal_error")
			require.NotContains(t, response.Body.String(), "test panic")
		}
	}

	logs := json.NewDecoder(&output)
	for _, status := range []int{200, 500, 200} {
		var record map[string]any
		require.NoError(t, logs.Decode(&record))
		require.Equal(t, "request handled", record["msg"])
		require.EqualValues(t, status, record["status"])
		if status == http.StatusInternalServerError {
			require.Equal(t, "ERROR", record["level"])
			require.Equal(t, "test panic", record["panic"])
			require.NotEmpty(t, record["stack"])
		}
	}
	require.ErrorIs(t, logs.Decode(new(any)), io.EOF)
	spans := recorder.Ended()
	require.Len(t, spans, 3)
	require.Len(t, loggedSpans, 3)
	require.True(t, loggedSpans[1].IsValid())
	require.Equal(t, spans[1].SpanContext(), loggedSpans[1])
	require.Equal(t, codes.Error, spans[1].Status().Code)
	require.NotEmpty(t, spans[1].Events())

	require.Equal(t, map[int64]uint64{200: 2, 500: 1}, requestDurationCounts(t, ctx, reader))
}

func requestDurationCounts(t *testing.T, ctx context.Context, reader *sdkmetric.ManualReader) map[int64]uint64 {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &data))
	counts := make(map[int64]uint64)
	for _, scope := range data.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name != "http.server.request.duration" {
				continue
			}
			histogram, ok := metric.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			for _, point := range histogram.DataPoints {
				status, ok := point.Attributes.Value(attribute.Key("http.response.status_code"))
				require.True(t, ok)
				counts[status.AsInt64()] += point.Count
			}
		}
	}
	return counts
}

func TestLoggingKeepsCommittedResponseOnPanic(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := middleware.Logging(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "partial response")
		panic("test panic")
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/partial", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "partial response", response.Body.String())
}
