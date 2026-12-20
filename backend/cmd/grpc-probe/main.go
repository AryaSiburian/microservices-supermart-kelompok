package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	inventoryv1 "github.com/nusantara-supermart/backend/gen/inventory/v1"
	"github.com/nusantara-supermart/backend/internal/inventoryclient"
)

func main() {
	target := flag.String("target", "inventory-grpc-svc.supermart-k8s.svc.cluster.local:50051", "gRPC server address")
	productID := flag.String("product", "p0000001-0000-0000-0000-000000000001", "product_id")
	warehouseID := flag.String("warehouse", "w0000001-0000-0000-0000-000000000001", "warehouse_id")
	flag.Parse()

	start := time.Now()
	client, err := inventoryclient.New(*target)
	if err != nil {
		log.Fatalf("dial %s: %v", *target, err)
	}
	defer client.Close()

	resp, err := client.CheckStock(context.Background(), &inventoryv1.CheckStockRequest{
		ProductId:   *productID,
		WarehouseId: *warehouseID,
	})
	if err != nil {
		log.Fatalf("gRPC CheckStock(%s): %v", *target, err)
	}
	out, _ := json.MarshalIndent(map[string]any{
		"protocol":      "gRPC HTTP/2 (Protobuf)",
		"target":        *target,
		"latency_ms":    float64(time.Since(start).Microseconds()) / 1000.0,
		"product_id":    resp.GetProductId(),
		"warehouse_id":  resp.GetWarehouseId(),
		"available_qty": resp.GetAvailableQty(),
		"in_stock":      resp.GetInStock(),
	}, "", "  ")
	fmt.Fprintln(os.Stdout, string(out))
}
