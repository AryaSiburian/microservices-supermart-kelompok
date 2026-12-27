package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nusantara-supermart/gateway-services/internal/obs"
)

func JSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("response encoding: %v", err)
	}
}

func Error(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		JSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	log.Printf("database read failed: %v", err)
	JSON(w, 503, map[string]string{"error": "database unavailable"})
}

func Serve(db *sql.DB, mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			JSON(w, 503, map[string]string{"status": "unhealthy"})
			return
		}
		JSON(w, 200, map[string]string{"status": "ok"})
	})
	server := &http.Server{Addr: ":8080", Handler: Observe(mux), ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	log.Printf("HTTP service listening on :8080")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// ObservedOptions configures ServeObserved for services with OpenTelemetry tracing,
// JSON slog logging, and a dedicated internal Prometheus /metrics port.
type ObservedOptions struct {
	Addr        string
	MetricsAddr string
	Metrics     *obs.Metrics
	Logger      *slog.Logger
	OnShutdown  func(context.Context)
}

func ServeObserved(db *sql.DB, mux *http.ServeMux, opts ObservedOptions) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			JSON(w, 503, map[string]string{"status": "unhealthy"})
			return
		}
		JSON(w, 200, map[string]string{"status": "ok"})
	})

	addr := opts.Addr
	if addr == "" {
		addr = ":8080"
	}
	metricsAddr := opts.MetricsAddr
	if metricsAddr == "" {
		metricsAddr = ":9091"
	}

	// Keep legacy Observe counter on :8080/metrics for existing gateway rate-limit tests,
	// while Prometheus RED metrics are served exclusively on the separate internal port.
	handler := Observe(obs.WrapHTTP(mux, opts.Metrics, opts.Logger))
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 3 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	metricsMux := http.NewServeMux()
	metricsMux.Handle("GET /metrics", opts.Metrics.Handler())
	metricsServer := &http.Server{
		Addr:              metricsAddr,
		Handler:           metricsMux,
		ReadHeaderTimeout: 3 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		if opts.Logger != nil {
			opts.Logger.Info("internal prometheus metrics server listening", slog.String("addr", metricsAddr))
		}
		if err := metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			if opts.Logger != nil {
				opts.Logger.Error("metrics server failed", slog.Any("error", err))
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
		_ = metricsServer.Shutdown(shutdownCtx)
		if opts.OnShutdown != nil {
			opts.OnShutdown(shutdownCtx)
		}
	}()

	if opts.Logger != nil {
		opts.Logger.Info("HTTP service listening", slog.String("addr", addr))
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		if opts.Logger != nil {
			opts.Logger.Error("HTTP server failed", slog.Any("error", err))
		}
		log.Fatal(err)
	}
}

// Internal telemetry separates data requests from health/measurement requests.
// It lets the rate-limit test verify that rejected traffic never reaches a provider.
func Observe(next http.Handler) http.Handler {
	var requests atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/metrics" {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			fmt.Fprintf(w, "supermart_data_requests_total %d\n", requests.Load())
			return
		}
		if r.URL.Path != "/healthz" {
			requests.Add(1)
		}
		next.ServeHTTP(w, r)
	})
}
