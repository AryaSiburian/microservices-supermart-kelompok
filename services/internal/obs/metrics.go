package obs

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// Metrics holds RED Prometheus collectors with bounded labels (service, route, status).
type Metrics struct {
	service  string
	registry *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewMetrics registers http_requests_total and http_request_duration_seconds on a dedicated registry.
func NewMetrics(serviceName string) *Metrics {
	reg := prometheus.NewRegistry()

	reqs := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP/gRPC requests handled by the service.",
	}, []string{"service", "route", "status"})

	dur := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "Duration of HTTP/gRPC requests in seconds.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 1.5, 2.5, 5.0},
	}, []string{"service", "route", "status"})

	reg.MustRegister(reqs, dur)

	return &Metrics{
		service:  serviceName,
		registry: reg,
		requests: reqs,
		duration: dur,
	}
}

// Handler returns the Prometheus HTTP handler for /metrics on the internal metrics port.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// Record records a single request observation with bounded labels.
func (m *Metrics) Record(route string, statusCode int, elapsed time.Duration) {
	status := strconv.Itoa(statusCode)
	m.requests.WithLabelValues(m.service, route, status).Inc()
	m.duration.WithLabelValues(m.service, route, status).Observe(elapsed.Seconds())
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// normalizePattern strips an optional Go 1.22 ServeMux method prefix ("GET /products/{id}" -> "/products/{id}").
func normalizePattern(pattern string) string {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return "unmatched"
	}
	if _, after, ok := strings.Cut(pattern, " "); ok {
		return strings.TrimSpace(after)
	}
	return pattern
}

// WrapHTTP wraps a ServeMux with otelhttp.NewHandler, RED metrics, and JSON request logging.
// Health and metrics endpoints are excluded from tracing and RED metrics.
func WrapHTTP(mux *http.ServeMux, m *Metrics, logger *slog.Logger) http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/health" || r.URL.Path == "/metrics" {
			mux.ServeHTTP(w, r)
			return
		}

		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		mux.ServeHTTP(rec, r)

		elapsed := time.Since(start)
		route := normalizePattern(r.Pattern)
		m.Record(route, rec.status, elapsed)

		if logger != nil {
			level := slog.LevelInfo
			if rec.status >= 500 {
				level = slog.LevelError
			} else if rec.status >= 400 {
				level = slog.LevelWarn
			}
			logger.Log(r.Context(), level, "http request completed",
				slog.String("method", r.Method),
				slog.String("route", route),
				slog.Int("status", rec.status),
				slog.Float64("duration_ms", float64(elapsed.Microseconds())/1000.0),
			)
		}
	})

	return otelhttp.NewHandler(
		inner,
		"http.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && r.URL.Path != "/health" && r.URL.Path != "/metrics"
		}),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			_, pattern := mux.Handler(r)
			if pattern != "" {
				return pattern
			}
			return r.Method + " unmatched"
		}),
	)
}
