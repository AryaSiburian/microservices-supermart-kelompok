package inventoryclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nusantara-supermart/gateway-services/internal/inventoryv1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

var ErrNotFound = errors.New("inventory stock not found")

type Stock struct {
	WarehouseID  string `json:"warehouse_id"`
	AvailableQty int64  `json:"available_qty"`
	InStock      bool   `json:"in_stock"`
}

// Client calls inventory-service over gRPC (default, using otelgrpc.NewClientHandler)
// or HTTP (using otelhttp.NewTransport) while propagating W3C TraceContext.
type Client struct {
	transport string
	conn      *grpc.ClientConn
	rpc       inventoryv1.InventoryServiceClient
	httpURL   string
	httpCli   *http.Client
}

// New creates an Inventory client configured for gRPC or HTTP transport.
func New(transport, grpcTarget, restBaseURL string) (*Client, error) {
	mode := strings.ToLower(strings.TrimSpace(transport))
	if mode == "" {
		mode = "grpc"
	}

	cli := &Client{
		transport: mode,
		httpURL:   strings.TrimRight(strings.TrimSpace(restBaseURL), "/"),
		httpCli: &http.Client{
			Transport: otelhttp.NewTransport(http.DefaultTransport),
			Timeout:   4 * time.Second,
		},
	}

	if mode == "http" {
		if cli.httpURL == "" {
			return nil, errors.New("INVENTORY_REST_URL is required when INVENTORY_TRANSPORT=http")
		}
		return cli, nil
	}

	if strings.TrimSpace(grpcTarget) == "" {
		return nil, errors.New("INVENTORY_GRPC_ADDR is required when INVENTORY_TRANSPORT=grpc")
	}

	conn, err := grpc.NewClient(
		grpcTarget,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	)
	if err != nil {
		return nil, fmt.Errorf("dial inventory grpc (%s): %w", grpcTarget, err)
	}
	cli.conn = conn
	cli.rpc = inventoryv1.NewInventoryServiceClient(conn)
	return cli, nil
}

func (c *Client) Transport() string {
	return c.transport
}

func (c *Client) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

func (c *Client) CheckStock(ctx context.Context, productID, warehouseID string) (Stock, error) {
	if c.transport == "http" {
		return c.checkStockHTTP(ctx, productID, warehouseID)
	}
	return c.checkStockGRPC(ctx, productID, warehouseID)
}

func (c *Client) checkStockGRPC(ctx context.Context, productID, warehouseID string) (Stock, error) {
	resp, err := c.rpc.CheckStock(ctx, &inventoryv1.CheckStockRequest{
		ProductId:   productID,
		WarehouseId: warehouseID,
	})
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			return Stock{}, fmt.Errorf("%w: %s", ErrNotFound, st.Message())
		}
		return Stock{}, err
	}
	return Stock{
		WarehouseID:  resp.GetWarehouseId(),
		AvailableQty: resp.GetAvailableQty(),
		InStock:      resp.GetInStock(),
	}, nil
}

func (c *Client) checkStockHTTP(ctx context.Context, productID, warehouseID string) (Stock, error) {
	q := url.Values{}
	q.Set("product_id", productID)
	q.Set("warehouse_id", warehouseID)
	endpoint := fmt.Sprintf("%s/api/v1/inventory/check-stock?%s", c.httpURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Stock{}, err
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return Stock{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return Stock{}, ErrNotFound
	}
	if resp.StatusCode >= 400 {
		return Stock{}, fmt.Errorf("inventory rest status %d", resp.StatusCode)
	}

	// protojson encodes int64 as string; decode flexibly using json.Number.
	var raw struct {
		WarehouseID  string      `json:"warehouse_id"`
		AvailableQty json.Number `json:"available_qty"`
		InStock      bool        `json:"in_stock"`
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return Stock{}, fmt.Errorf("decode inventory response: %w", err)
	}
	qty, _ := raw.AvailableQty.Int64()
	return Stock{
		WarehouseID:  raw.WarehouseID,
		AvailableQty: qty,
		InStock:      raw.InStock,
	}, nil
}
