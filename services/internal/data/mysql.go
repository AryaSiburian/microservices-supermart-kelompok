package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var dbTracer = otel.Tracer("github.com/nusantara-supermart/gateway-services/internal/data")

func Open() (*sql.DB, error) {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = os.Getenv("MYSQL_USER"), os.Getenv("MYSQL_PASSWORD"), os.Getenv("MYSQL_DATABASE")
	if cfg.User == "" || cfg.Passwd == "" || cfg.DBName == "" {
		return nil, fmt.Errorf("MYSQL_USER, MYSQL_PASSWORD and MYSQL_DATABASE are required")
	}
	host, port := os.Getenv("MYSQL_HOST"), os.Getenv("MYSQL_PORT")
	if host == "" {
		host = "mysql"
	}
	if port == "" {
		port = "3306"
	}
	cfg.Net, cfg.Addr, cfg.ParseTime = "tcp", net.JoinHostPort(host, port), true
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 3*time.Second, 3*time.Second, 3*time.Second
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(3 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type Product struct {
	ID          string      `json:"id"`
	SKU         string      `json:"sku"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	BasePrice   json.Number `json:"base_price"`
}

type OrderProduct struct {
	Product
	Quantity  int         `json:"quantity"`
	UnitPrice json.Number `json:"unit_price"`
}

type Item struct {
	ProductID string      `json:"product_id"`
	Quantity  int         `json:"quantity"`
	UnitPrice json.Number `json:"unit_price"`
	Subtotal  json.Number `json:"subtotal"`
}

type Order struct {
	ID               string      `json:"id"`
	OrderNumber      string      `json:"order_number"`
	Status           string      `json:"status"`
	TotalGrossAmount json.Number `json:"total_gross_amount"`
	DiscountAmount   json.Number `json:"discount_amount"`
	TaxAmount        json.Number `json:"tax_amount"`
	ShippingFee      json.Number `json:"shipping_fee"`
	TotalNetAmount   json.Number `json:"total_net_amount"`
	Items            []Item      `json:"items"`
}

func ProductByID(ctx context.Context, db *sql.DB, id string) (Product, error) {
	ctx, span := dbTracer.Start(ctx, "catalog.db.get_product",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("db.system", "mysql"),
			attribute.String("db.operation", "SELECT"),
			attribute.String("db.sql.table", "products"),
			attribute.String("product.id", id),
		),
	)
	defer span.End()

	var p Product
	var price string
	err := db.QueryRowContext(ctx, `SELECT id,sku,title,COALESCE(description,''),base_price
		FROM products WHERE id=? AND is_published=1`, id).Scan(&p.ID, &p.SKU, &p.Title, &p.Description, &price)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
		return p, err
	}
	p.BasePrice = json.Number(price)
	return p, nil
}

// This read adapter uses the existing shared legacy schema. It follows the
// actual order_items relationship, never assuming order_id equals product_id.
func ProductsByOrder(ctx context.Context, db *sql.DB, id string) ([]OrderProduct, error) {
	ctx, span := dbTracer.Start(ctx, "catalog.db.get_order_products",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("db.system", "mysql"),
			attribute.String("db.operation", "SELECT"),
			attribute.String("db.sql.table", "order_items"),
		),
	)
	defer span.End()

	var exists int
	if err := db.QueryRowContext(ctx, "SELECT 1 FROM orders WHERE id=?", id).Scan(&exists); err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT p.id,p.sku,p.title,COALESCE(p.description,''),
		p.base_price,oi.quantity,oi.unit_price FROM order_items oi
		JOIN products p ON p.id=oi.product_id WHERE oi.order_id=? ORDER BY oi.id`, id)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
		return nil, err
	}
	defer rows.Close()
	products := make([]OrderProduct, 0)
	for rows.Next() {
		var p OrderProduct
		var price, unit string
		if err = rows.Scan(&p.ID, &p.SKU, &p.Title, &p.Description, &price, &p.Quantity, &unit); err != nil {
			span.RecordError(err)
			span.SetStatus(otelcodes.Error, err.Error())
			return nil, err
		}
		p.BasePrice, p.UnitPrice = json.Number(price), json.Number(unit)
		products = append(products, p)
	}
	if err = rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
		return nil, err
	}
	return products, nil
}

func OrderByID(ctx context.Context, db *sql.DB, id string) (Order, error) {
	var o Order
	var gross, discount, tax, shipping, total string
	err := db.QueryRowContext(ctx, `SELECT o.id,o.order_number,s.status_code,o.total_gross_amount,
		o.discount_amount,o.tax_amount,o.shipping_fee,o.total_net_amount
		FROM orders o JOIN order_statuses s ON s.id=o.order_status_id WHERE o.id=?`, id).
		Scan(&o.ID, &o.OrderNumber, &o.Status, &gross, &discount, &tax, &shipping, &total)
	if err != nil {
		return o, err
	}
	o.TotalGrossAmount, o.DiscountAmount, o.TaxAmount, o.ShippingFee, o.TotalNetAmount =
		json.Number(gross), json.Number(discount), json.Number(tax), json.Number(shipping), json.Number(total)
	rows, err := db.QueryContext(ctx, `SELECT product_id,quantity,unit_price,subtotal
		FROM order_items WHERE order_id=? ORDER BY id`, id)
	if err != nil {
		return o, err
	}
	defer rows.Close()
	o.Items = make([]Item, 0)
	for rows.Next() {
		var item Item
		var unit, subtotal string
		if err = rows.Scan(&item.ProductID, &item.Quantity, &unit, &subtotal); err != nil {
			return o, err
		}
		item.UnitPrice, item.Subtotal = json.Number(unit), json.Number(subtotal)
		o.Items = append(o.Items, item)
	}
	return o, rows.Err()
}

type Shipment struct {
	ID               string      `json:"id"`
	OrderID          string      `json:"order_id"`
	CourierServiceID string      `json:"courier_service_id"`
	TrackingNumber   string      `json:"tracking_number"`
	WeightKG         json.Number `json:"weight_kg"`
	CurrentStatus    string      `json:"current_status"`
	ServiceName      string      `json:"service_name"`
	EstimatedDays    string      `json:"estimated_days"`
}

func ShipmentByOrder(ctx context.Context, db *sql.DB, orderID string) (Shipment, error) {
	var s Shipment
	var weight string
	err := db.QueryRowContext(ctx, `SELECT so.id,so.order_id,so.courier_service_id,
		so.tracking_number,so.weight_kg,so.current_status,cs.service_name,cs.estimated_days
		FROM shipping_orders so JOIN courier_services cs ON cs.id=so.courier_service_id
		WHERE so.order_id=?`, orderID).Scan(&s.ID, &s.OrderID, &s.CourierServiceID,
		&s.TrackingNumber, &weight, &s.CurrentStatus, &s.ServiceName, &s.EstimatedDays)
	s.WeightKG = json.Number(weight)
	return s, err
}
