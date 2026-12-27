package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nusantara-supermart/gateway-services/internal/data"
	"github.com/nusantara-supermart/gateway-services/internal/httpapi"
	"github.com/nusantara-supermart/gateway-services/internal/inventoryclient"
	"github.com/nusantara-supermart/gateway-services/internal/obs"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	defaultServiceName = "catalog-service"
	defaultWarehouseID = "w0000001-0000-0000-0000-000000000001"
)

type productWithStock struct {
	data.Product
	Stock *inventoryclient.Stock `json:"stock,omitempty"`
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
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

	db, err := data.Open()
	if err != nil {
		logger.Error("failed to connect to MySQL", slog.Any("error", err))
		_ = shutdownTracer(context.Background())
		os.Exit(1)
	}
	defer db.Close()

	var invClient *inventoryclient.Client
	invTransport := env("INVENTORY_TRANSPORT", "grpc")
	invGRPCAddr := strings.TrimSpace(os.Getenv("INVENTORY_GRPC_ADDR"))
	invRESTURL := strings.TrimSpace(os.Getenv("INVENTORY_REST_URL"))
	if invGRPCAddr != "" || invRESTURL != "" {
		invClient, err = inventoryclient.New(invTransport, invGRPCAddr, invRESTURL)
		if err != nil {
			logger.Error("failed to initialize inventory client", slog.Any("error", err))
			_ = shutdownTracer(context.Background())
			os.Exit(1)
		}
		defer invClient.Close()
		logger.Info("inventory client initialized",
			slog.String("transport", invClient.Transport()),
			slog.String("grpc_addr", invGRPCAddr),
			slog.String("rest_url", invRESTURL),
		)
	}

	warehouseDefault := env("DEFAULT_WAREHOUSE_ID", defaultWarehouseID)
	tracer := otel.Tracer("github.com/nusantara-supermart/gateway-services/catalog")
	metrics := obs.NewMetrics(serviceName)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /products/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()

		productID := r.PathValue("id")
		warehouseID := strings.TrimSpace(r.URL.Query().Get("warehouse_id"))
		if warehouseID == "" {
			warehouseID = warehouseDefault
		}

		rootSpan := trace.SpanFromContext(ctx)
		rootSpan.SetAttributes(
			attribute.String("product.id", productID),
			attribute.String("warehouse.id", warehouseID),
		)

		p, err := data.ProductByID(ctx, db, productID)
		if err != nil {
			rootSpan.RecordError(err)
			rootSpan.SetStatus(otelcodes.Error, err.Error())
			if errors.Is(err, sql.ErrNoRows) {
				logger.WarnContext(ctx, "product not found", slog.String("product_id", productID))
				httpapi.JSON(w, http.StatusNotFound, map[string]string{"error": "product not found"})
				return
			}
			logger.ErrorContext(ctx, "catalog database read failed", slog.String("product_id", productID), slog.Any("error", err))
			httpapi.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
			return
		}

		resp := productWithStock{Product: p}

		if invClient != nil {
			stockCtx, stockSpan := tracer.Start(ctx, "catalog.fetch_inventory_stock",
				trace.WithAttributes(
					attribute.String("product.id", productID),
					attribute.String("warehouse.id", warehouseID),
					attribute.String("inventory.transport", invClient.Transport()),
				),
			)
			stock, stockErr := invClient.CheckStock(stockCtx, productID, warehouseID)
			if stockErr != nil {
				stockSpan.RecordError(stockErr)
				stockSpan.SetStatus(otelcodes.Error, stockErr.Error())
				stockSpan.End()

				rootSpan.RecordError(stockErr)
				rootSpan.SetStatus(otelcodes.Error, stockErr.Error())

				if errors.Is(stockErr, inventoryclient.ErrNotFound) {
					logger.WarnContext(ctx, "inventory stock not found for product",
						slog.String("product_id", productID),
						slog.String("warehouse_id", warehouseID),
						slog.Any("error", stockErr),
					)
					httpapi.JSON(w, http.StatusNotFound, map[string]string{"error": "stock not found"})
					return
				}

				logger.ErrorContext(ctx, "inventory service call failed",
					slog.String("product_id", productID),
					slog.String("warehouse_id", warehouseID),
					slog.Any("error", stockErr),
				)
				httpapi.JSON(w, http.StatusBadGateway, map[string]string{"error": "inventory service unavailable"})
				return
			}
			stockSpan.SetAttributes(
				attribute.Int64("inventory.available_qty", stock.AvailableQty),
				attribute.Bool("inventory.in_stock", stock.InStock),
			)
			stockSpan.End()
			resp.Stock = &stock
		}

		logger.InfoContext(ctx, "product details retrieved",
			slog.String("product_id", productID),
			slog.String("warehouse_id", warehouseID),
		)
		httpapi.JSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /orders/{id}/products", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()

		id := r.PathValue("id")
		products, err := data.ProductsByOrder(ctx, db, id)
		if err != nil {
			span := trace.SpanFromContext(ctx)
			span.RecordError(err)
			span.SetStatus(otelcodes.Error, err.Error())
			if errors.Is(err, sql.ErrNoRows) {
				logger.WarnContext(ctx, "order not found", slog.String("order_id", id))
				httpapi.JSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
				return
			}
			logger.ErrorContext(ctx, "order products query failed", slog.String("order_id", id), slog.Any("error", err))
			httpapi.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
			return
		}
		logger.InfoContext(ctx, "order products retrieved", slog.String("order_id", id), slog.Int("count", len(products)))
		httpapi.JSON(w, http.StatusOK, map[string]any{"order_id": id, "products": products})
	})

	httpapi.ServeObserved(db, mux, httpapi.ObservedOptions{
		Addr:        env("HTTP_ADDR", ":8080"),
		MetricsAddr: env("METRICS_ADDR", ":9091"),
		Metrics:     metrics,
		Logger:      logger,
		OnShutdown: func(shutdownCtx context.Context) {
			if err := shutdownTracer(shutdownCtx); err != nil {
				logger.Error("failed to flush tracer on shutdown", slog.Any("error", err))
			} else {
				logger.Info("tracer flushed cleanly on shutdown")
			}
		},
	})
}
