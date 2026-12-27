package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestLoggerIncludesServiceTraceAndSpanID(t *testing.T) {
	tp := sdktrace.NewTracerProvider()
	defer tp.Shutdown(context.Background())

	var buf bytes.Buffer
	logger := NewLoggerWithWriter("catalog-service", &buf)

	ctx, span := tp.Tracer("test").Start(context.Background(), "test-op")
	expectedTraceID := span.SpanContext().TraceID().String()
	expectedSpanID := span.SpanContext().SpanID().String()

	logger.InfoContext(ctx, "hello observability")
	span.End()

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("invalid json log: %v (raw=%q)", err, buf.String())
	}
	if entry["service"] != "catalog-service" {
		t.Fatalf("expected service=catalog-service, got %v", entry["service"])
	}
	if entry["trace_id"] != expectedTraceID {
		t.Fatalf("expected trace_id=%s, got %v", expectedTraceID, entry["trace_id"])
	}
	if entry["span_id"] != expectedSpanID {
		t.Fatalf("expected span_id=%s, got %v", expectedSpanID, entry["span_id"])
	}
}

func TestWrapHTTPRecordsRoutePatternNotRawID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /products/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	metrics := NewMetrics("catalog-service")
	handler := WrapHTTP(mux, metrics, nil)

	for _, path := range []string{"/products/p0000001-0000-0000-0000-000000000001", "/products/other-id", "/healthz"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("path %s returned %d", path, w.Code)
		}
	}

	scrape := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()

	if !strings.Contains(body, `http_requests_total{route="/products/{id}",service="catalog-service",status="200"} 2`) {
		t.Fatalf("expected aggregated counter with route pattern, got:\n%s", body)
	}
	if !strings.Contains(body, `http_request_duration_seconds_count{route="/products/{id}",service="catalog-service",status="200"} 2`) {
		t.Fatalf("expected histogram with route pattern, got:\n%s", body)
	}
	if strings.Contains(body, "p0000001") || strings.Contains(body, "other-id") || strings.Contains(body, "/healthz") {
		t.Fatalf("high-cardinality ID or healthz leaked into metrics:\n%s", body)
	}
}
