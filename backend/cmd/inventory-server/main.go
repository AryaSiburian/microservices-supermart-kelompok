package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	inventoryv1 "github.com/nusantara-supermart/backend/gen/inventory/v1"
	"github.com/nusantara-supermart/backend/internal/inventory"
	"github.com/nusantara-supermart/backend/pkg/config"
	"github.com/nusantara-supermart/backend/pkg/database"
	"github.com/nusantara-supermart/backend/pkg/obs"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
)

const defaultServiceName = "inventory-service"

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func main() {
	serviceName := env("OTEL_SERVICE_NAME", defaultServiceName)
	logger := obs.NewLogger(serviceName)
	slog.SetDefault(logger)

	shutdownTracer, err := obs.InitTracer(context.Background(), serviceName)
	if err != nil {
		logger.Error("failed to initialize OpenTelemetry tracer", slog.Any("error", err))
		os.Exit(1)
	}

	db, err := database.ConnectMySQL(config.LoadConfig())
	if err != nil {
		logger.Error("failed to connect to MySQL", slog.Any("error", err))
		_ = shutdownTracer(context.Background())
		os.Exit(1)
	}
	defer db.Close()

	// Reuse the full 25-connection pool instead of churning TCP connections
	// under concurrent benchmark load. This tuning applies only to Inventory.
	db.SetMaxIdleConns(25)

	service := inventory.NewSyncService(db)
	metrics := obs.NewMetrics(serviceName)

	listener, err := net.Listen("tcp", env("INVENTORY_GRPC_ADDR", "127.0.0.1:50051"))
	if err != nil {
		logger.Error("failed to listen for gRPC", slog.Any("error", err))
		_ = shutdownTracer(context.Background())
		os.Exit(1)
	}

	rpc := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.UnaryInterceptor(metrics.UnaryServerInterceptor(logger)),
	)
	inventoryv1.RegisterInventoryServiceServer(rpc, inventory.NewRPCServer(service))

	// net/http without TLS/h2c only serves HTTP/1.x, ensuring the REST baseline.
	restMux := inventory.NewRESTMux(service)
	rest := &http.Server{
		Addr:              env("INVENTORY_REST_ADDR", "127.0.0.1:8081"),
		Handler:           obs.WrapHTTP(restMux, metrics, logger),
		ReadHeaderTimeout: 5 * time.Second,
	}

	metricsMux := http.NewServeMux()
	metricsMux.Handle("GET /metrics", metrics.Handler())
	metricsServer := &http.Server{
		Addr:              env("METRICS_ADDR", "0.0.0.0:9091"),
		Handler:           metricsMux,
		ReadHeaderTimeout: 3 * time.Second,
		WriteTimeout:      5 * time.Second,
	}

	failures := make(chan error, 3)
	go func() {
		if err := rpc.Serve(listener); err != nil {
			failures <- err
		}
	}()
	go func() {
		if err := rest.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failures <- err
		}
	}()
	go func() {
		if err := metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failures <- err
		}
	}()

	logger.Info("inventory provider listening",
		slog.String("rest_addr", rest.Addr),
		slog.String("grpc_addr", listener.Addr().String()),
		slog.String("metrics_addr", metricsServer.Addr),
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-failures:
		logger.Error("server stopped unexpectedly", slog.Any("error", err))
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_ = rest.Shutdown(shutdownCtx)
	_ = metricsServer.Shutdown(shutdownCtx)

	done := make(chan struct{})
	go func() {
		rpc.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
	case <-shutdownCtx.Done():
		rpc.Stop()
	}

	if err := shutdownTracer(shutdownCtx); err != nil {
		logger.Error("failed to flush tracer on shutdown", slog.Any("error", err))
	} else {
		logger.Info("tracer flushed cleanly on shutdown")
	}
}
