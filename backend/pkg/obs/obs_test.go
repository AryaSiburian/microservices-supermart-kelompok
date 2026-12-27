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
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGRPCStatusToHTTP(t *testing.T) {
	cases := []struct {
		code codes.Code
		want int
	}{
		{codes.OK, http.StatusOK},
		{codes.InvalidArgument, http.StatusBadRequest},
		{codes.NotFound, http.StatusNotFound},
		{codes.FailedPrecondition, http.StatusPreconditionFailed},
		{codes.Unavailable, http.StatusServiceUnavailable},
		{codes.DeadlineExceeded, http.StatusGatewayTimeout},
		{codes.Internal, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		if got := GRPCStatusToHTTP(tc.code); got != tc.want {
			t.Fatalf("GRPCStatusToHTTP(%v) = %d, want %d", tc.code, got, tc.want)
		}
	}
}

func TestUnaryServerInterceptorRecordsMetricsAndJSONTraceLog(t *testing.T) {
	tp := sdktrace.NewTracerProvider()
	defer tp.Shutdown(context.Background())

	var logBuf bytes.Buffer
	logger := NewLoggerWithWriter("inventory-service", &logBuf)
	metrics := NewMetrics("inventory-service")
	interceptor := metrics.UnaryServerInterceptor(logger)

	ctx, span := tp.Tracer("test").Start(context.Background(), "grpc-test")
	expectedTraceID := span.SpanContext().TraceID().String()
	expectedSpanID := span.SpanContext().SpanID().String()

	info := &grpc.UnaryServerInfo{FullMethod: "/supermart.inventory.v1.InventoryService/CheckStock"}

	_, err := interceptor(ctx, nil, info, func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = interceptor(ctx, nil, info, func(ctx context.Context, req any) (any, error) {
		return nil, status.Error(codes.Internal, "simulated failure")
	})
	if status.Code(err) != codes.Internal {
		t.Fatalf("expected Internal, got %v", err)
	}
	span.End()

	scrape := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()

	if !strings.Contains(body, `http_requests_total{route="/supermart.inventory.v1.InventoryService/CheckStock",service="inventory-service",status="200"} 1`) {
		t.Fatalf("missing 200 metric:\n%s", body)
	}
	if !strings.Contains(body, `http_requests_total{route="/supermart.inventory.v1.InventoryService/CheckStock",service="inventory-service",status="500"} 1`) {
		t.Fatalf("missing 500 metric:\n%s", body)
	}

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 json log lines, got %d: %s", len(lines), logBuf.String())
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("invalid json log: %v", err)
	}
	if first["service"] != "inventory-service" || first["trace_id"] != expectedTraceID || first["span_id"] != expectedSpanID {
		t.Fatalf("unexpected trace fields in log: %+v", first)
	}
}
