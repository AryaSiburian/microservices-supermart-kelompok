# Observabilitas Nusantara SuperMart (`catalog-service` & `inventory-service`)

Dokumentasi ini menjelaskan implementasi Three Pillars of Observability (**Distributed Tracing**, **Structured JSON Logging**, dan **RED Prometheus Metrics + Grafana Dashboard**) pada repositori Nusantara SuperMart untuk **Pertemuan 14 / Tugas 8** pada cabang `feat/observability`.

---

## 1. Arsitektur Observabilitas

Alur permintaan sinkron lintas layanan yang diinstrumentasi pada tahap ini:

```
Client
  │  HTTP GET /api/v1/catalog/products/{id}?warehouse_id=...
  ▼
gateway-entry (Nginx :8000 -> :8080)
  ▼
api-gateway (KrakenD 2.6.3 :8080)
  ▼  HTTP GET /products/{id}   [otelhttp.NewHandler]
catalog-service (:8080)
  ├── Custom span: catalog.db.get_product (MySQL SELECT products)
  ├── Custom span: catalog.fetch_inventory_stock
  └── gRPC CheckStock [otelgrpc.NewClientHandler()] (atau HTTP via otelhttp.NewTransport)
        │  Propagasi W3C traceparent + baggage
        ▼  gRPC :50051 [otelgrpc.NewServerHandler()]
inventory-service (:50051 gRPC / :8081 REST)
  ├── Custom span (opsional): inventory.simulate_delay (SIMULATE_DELAY_MS)
  ├── Custom span (opsional): inventory.simulate_error (SIMULATE_ERROR)
  └── Custom span: inventory.db.check_stock (MySQL SELECT inventory_stocks)
```

### Pilar Observabilitas & Endpoint

| Komponen | Port / Endpoint | Akses Jaringan | Fungsi |
| :--- | :--- | :--- | :--- |
| **Jaeger** (`jaegertracing/all-in-one:1.60`) | UI `http://localhost:16686`, OTLP `:4317` (gRPC) / `:4318` (HTTP) | UI lokal (`127.0.0.1:16686`), OTLP internal `jaeger:4317` | Menerima trace OTLP dari `catalog-service` & `inventory-service` dan menampilkan waterfall spans |
| **Prometheus** (`prom/prometheus:v2.55.1`) | `http://localhost:9090` | UI lokal (`127.0.0.1:9090`) | Scrape endpoint internal `/metrics` tiap `15s` ([observability/prometheus/prometheus.yml](../observability/prometheus/prometheus.yml)) |
| **Grafana** (`grafana/grafana:11.3.1`) | `http://localhost:3000` (`admin` / `admin`) | UI lokal (`127.0.0.1:3000`) | Auto-provision datasource Prometheus & dashboard **`Nusantara SuperMart — Observability`** |
| **Metrics internal `catalog-service`** | `http://catalog-service:9091/metrics` | Privat Docker (`expose: ["9091"]`, tanpa `ports`, tidak lewat gateway/Ingress) | `http_requests_total`, `http_request_duration_seconds` (`service`, `route`, `status`) |
| **Metrics internal `inventory-service`** | `http://inventory-service:9091/metrics` | Privat Docker (`expose: ["9091"]`, tanpa `ports`, tidak lewat gateway/Ingress) | `http_requests_total`, `http_request_duration_seconds` (mencatat request gRPC & REST dengan pemetaan kode gRPC → HTTP status) |

### Pencegahan High-Cardinality & Keamanan `/metrics`
- Label Prometheus **dibatasi** hanya pada `service`, `route`, dan `status`:
  - `catalog-service`: `route="/products/{id}"` (pola route dari Go `ServeMux`, bukan UUID produk mentah).
  - `inventory-service`: `route="/supermart.inventory.v1.InventoryService/CheckStock"` (nama metode gRPC) atau `route="/api/v1/inventory/check-stock"` (pola REST).
  - Tidak ada `product_id`, `user_id`, `order_id`, atau `warehouse_id` di label Prometheus.
- Endpoint `/metrics` berjalan di port internal terpisah `:9091` dan hanya di-`expose` pada jaringan privat `supermart-net` (tidak di-publish ke host, tidak ada rute di `gateway/krakend.json` maupun `k8s/50-ingress.yaml`).

---

## 2. Cara Menjalankan

### Prasyarat
- Docker Engine / Docker Desktop aktif (`docker compose version`).
- Go 1.25+ / 1.26+ (bila menjalankan `go build` / `go test` lokal).

### Menjalankan Unit Test & Build Go
```bash
(cd services && go build ./... && go test -v ./...)
(cd backend && go build ./... && go test -v ./...)
```

### Menjalankan Stack via Docker Compose
```bash
docker compose up -d --build --wait --wait-timeout 180
docker compose ps
```

Periksa UI yang tersedia:
- **Jaeger UI**: `http://localhost:16686`
- **Prometheus Targets**: `http://localhost:9090/targets`
- **Grafana Dashboard**: `http://localhost:3000/d/supermart-observability` (login `admin` / `admin`)

---

## 3. Cara Menguji (3 Skenario + Traffic Generator)

### Menjalankan Pengujian Otomatis End-to-End
Skrip [scripts/test-observability.sh](../scripts/test-observability.sh) menjalankan seluruh skenario (Normal, Lambat 1000 ms, Galat 404 & 5xx), mengirim trafik selama 3 menit (default `TRAFFIC_DURATION_SEC=180`) untuk mengisi panel Grafana `[5m]`, memverifikasi trace lintas service di Jaeger, menjalankan `grep <trace_id>` di log JSON kedua service, dan memverifikasi Prometheus targets serta query PromQL:

```bash
bash scripts/test-observability.sh
```

### Menjalankan Skenario Secara Manual

1. **Skenario Normal (HTTP 200 lintas 2 service)**
   ```bash
   SIMULATE_DELAY_MS=0 SIMULATE_ERROR=false docker compose up -d --no-deps --wait inventory-service
   curl -i "http://127.0.0.1:8000/api/v1/catalog/products/p0000001-0000-0000-0000-000000000001?warehouse_id=w0000001-0000-0000-0000-000000000001"
   ```

2. **Skenario Lambat (Delay 1000 ms di `inventory-service`)**
   ```bash
   SIMULATE_DELAY_MS=1000 SIMULATE_ERROR=false docker compose up -d --no-deps --wait inventory-service
   curl -i -w '\ntime_total=%{time_total}s\n' \
     "http://127.0.0.1:8000/api/v1/catalog/products/p0000001-0000-0000-0000-000000000001?warehouse_id=w0000001-0000-0000-0000-000000000001"
   ```

3. **Skenario Galat (404 & 5xx Terkendali)**
   ```bash
   # 404: produk tidak ditemukan di catalog-service
   curl -i "http://127.0.0.1:8000/api/v1/catalog/products/non-existent-product-id"

   # 404 lintas 2 service: stok tidak ditemukan di inventory-service
   curl -i "http://127.0.0.1:8000/api/v1/catalog/products/p0000001-0000-0000-0000-000000000001?warehouse_id=non-existent-warehouse"

   # 5xx terkendali via SIMULATE_ERROR=true di inventory-service
   SIMULATE_DELAY_MS=0 SIMULATE_ERROR=true docker compose up -d --no-deps --wait inventory-service
   curl -i "http://127.0.0.1:8000/api/v1/catalog/products/p0000001-0000-0000-0000-000000000001?warehouse_id=w0000001-0000-0000-0000-000000000001"

   # Kembalikan ke normal
   SIMULATE_DELAY_MS=0 SIMULATE_ERROR=false docker compose up -d --no-deps --wait inventory-service
   ```

4. **Korelasi Log JSON dengan `trace_id`**
   ```bash
   TRACE_ID="<salin_trace_id_dari_jaeger>"
   docker compose logs catalog-service | grep "$TRACE_ID"
   docker compose logs inventory-service | grep "$TRACE_ID"
   ```

5. **Cara Mengambil Token JWT (Opsional bila profil `legacy` / `backend` diaktifkan)**
   ```bash
   docker compose --profile legacy up -d --wait backend
   curl -s -X POST http://127.0.0.1:8000/api/v1/auth/login \
     -H "Content-Type: application/json" \
     -d '{"email":"admin@nusantara.co.id","password":"password123"}'
   ```

---

## 4. Analisis Bottleneck (Persentase Durasi Span Terlama terhadap Total Trace)

Rumus perhitungan kontribusi bottleneck pada waterfall Jaeger:

$$\text{Persentase Kontribusi (\%)} = \frac{\text{Durasi Span Terlama}}{\text{Total Durasi Trace}} \times 100\%$$

### Hasil Pengukuran Aktual pada Skenario Lambat (`SIMULATE_DELAY_MS=1000`)

Contoh trace aktual dari Jaeger (`trace_id = 1f5f4ef28940d3a32a7809c12a88813f`, total durasi transaksi **`1005.09 ms`**):

| Service | Operation / Span | Durasi (ms) | Persentase terhadap Total Trace |
| :--- | :--- | ---: | ---: |
| `catalog-service` | `GET /products/{id}` (Root Span) | 1005.09 ms | 100.00% |
| `catalog-service` | `catalog.db.get_product` (MySQL SELECT) | 1.15 ms | 0.11% |
| `catalog-service` | `catalog.fetch_inventory_stock` | 1003.70 ms | 99.86% |
| `catalog-service` | `supermart.inventory.v1.InventoryService/CheckStock` (gRPC Client) | 1003.60 ms | 99.85% |
| `inventory-service` | `supermart.inventory.v1.InventoryService/CheckStock` (gRPC Server) | 1002.67 ms | 99.76% |
| **`inventory-service`** | **`inventory.simulate_delay` (Span Operasi Terlama)** | **1000.39 ms** | **99.53%** |
| `inventory-service` | `inventory.db.check_stock` (MySQL SELECT) | 1.89 ms | 0.19% |

- **Kesimpulan Bottleneck**: Span leaf terlama adalah `inventory.simulate_delay` pada `inventory-service` dengan durasi **`1000.39 ms`** atau **`99.53%`** dari total durasi transaksi (`1005.09 ms`), sedangkan panggilan `inventory-service` secara keseluruhan (`CheckStock` server span) menyumbang **`99.76%`** (`1002.67 ms`). Kueri MySQL pada `catalog-service` (`1.15 ms`, `0.11%`) dan `inventory-service` (`1.89 ms`, `0.19%`) berjalan sangat cepat, sehingga akar perlambatan langsung terisolasi pada proses hilir `inventory-service`.

### Hasil Pengukuran Skenario Normal & Galat

- **Normal (`trace_id = bb3a163118d92d0ab12ffc934a40134b`)**: Total durasi **`14.55 ms`**; span leaf terlama adalah `inventory.db.check_stock` sebesar **`3.92 ms`** (**`26.93%`** dari total trace), dan `grep bb3a163118d92d0ab12ffc934a40134b` muncul di log JSON `catalog-service` (`span_id = 2b3c82fe3de34d10`) serta `inventory-service` (`span_id = adaa2bf780885362`).
- **Galat 404 lintas 2 service (`trace_id = 707aabd4a755066bd1c394eec804ff1c`)**: `inventory.db.check_stock` dan gRPC `CheckStock` (`rpc.grpc.status_code = 5 / NotFound`) ditandai `otel.status_code = ERROR` + `span.RecordError`, diteruskan ke `catalog-service` menjadi HTTP `404`.
- **Galat 5xx terkendali (`trace_id = 162687349ff5bfb24c929aeb15fd1a8c`)**: `SIMULATE_ERROR=true` memicu `inventory.simulate_error` (`rpc.grpc.status_code = 13 / Internal`, dipetakan ke status `500` di metrik Prometheus) dan HTTP `502` di `catalog-service`, keduanya mencatat exception event dan status `ERROR`.

### Hasil Pengamatan Prometheus & Grafana RED (`[5m]`) saat Simulasi Trafik 3 Menit

- **Prometheus Targets**: `catalog-service:9091` (**UP**), `inventory-service:9091` (**UP**), `prometheus` (**UP**).
- **Grafana Dashboard (`Nusantara SuperMart — Observability`)**:
  - **Rate (RPS)**: `catalog-service ≈ 1.66 req/s`, `inventory-service ≈ 1.35 req/s`.
  - **Errors (Error Rate 5xx %)**: naik ke **`~29.1%`** selama fase simulasi `SIMULATE_ERROR=true` (sebelumnya `0%`).
  - **Duration (Latency)**: **`p95 ≈ 1.20 s`**, **`p99 ≈ 1.44 s`**, dibanding **`avg ≈ 0.083 s`** — memperlihatkan bagaimana metrik persentil ekor (`p95`/`p99`) segera menangkap lonjakan bottleneck 1000 ms yang hampir tersembunyi jika hanya melihat nilai rata-rata.

---

## 5. Daftar Screenshot Wajib untuk Laporan Tugas 8

Ambil tangkapan layar berikut setelah menjalankan `bash scripts/test-observability.sh`:

1. **Jaeger UI — Trace Skenario Lambat (Waterfall Bottleneck 1000 ms)**
   - Buka `http://localhost:16686`, pilih Service `catalog-service`, klik trace dengan durasi `~1.0s`.
   - Pastikan terlihat dalam satu `trace_id`: root span `catalog-service` (`GET /products/{id}`), custom span `catalog.db.get_product`, client span gRPC `CheckStock`, server span `inventory-service`, span `inventory.simulate_delay` (`~1000 ms`), dan `inventory.db.check_stock`.
2. **Jaeger UI — Trace Skenario Galat (404 & 5xx)**
   - Pilih trace bertanda ikon error merah (`otel.status_code = ERROR`) untuk:
     - **Galat 404 lintas service** (`warehouse_id=non-existent-warehouse`), expand bagian `Logs/Events` untuk memperlihatkan `exception` hasil `span.RecordError(err)`.
     - **Galat 5xx terkendali** (`SIMULATE_ERROR=true`), expand span error di `inventory-service` dan `catalog-service`.
3. **Terminal — Korelasi Log JSON via `grep <trace_id>`**
   - Jalankan `docker compose logs --no-log-prefix catalog-service inventory-service | grep "<trace_id>"`.
   - Pastikan terlihat output JSON dari **kedua** service (`"service":"catalog-service"` dan `"service":"inventory-service"`) memuat `"trace_id"` yang sama persis dengan Jaeger beserta `"span_id"`.
4. **Prometheus UI — Status → Targets**
   - Buka `http://localhost:9090/targets`.
   - Pastikan target `catalog-service` (`catalog-service:9091/metrics`), `inventory-service` (`inventory-service:9091/metrics`), dan `prometheus` seluruhnya berstatus **`UP`** (hijau).
5. **Grafana UI — Dashboard `Nusantara SuperMart — Observability` (Metode RED)**
   - Buka `http://localhost:3000/d/supermart-observability` (pilih rentang waktu `Last 15 minutes`).
   - Pastikan ketiga panel menampilkan data grafik yang jelas:
     - **Rate — Request Rate (RPS) `[5m]`** (`catalog-service`, `inventory-service`, `total`)
     - **Errors — Error Rate 5xx (%) `[5m]`** (memperlihatkan lonjakan persentase 5xx saat fase `SIMULATE_ERROR=true`)
     - **Duration — Latency p95, p99 & Average `[5m]`** (memperlihatkan lonjakan p95/p99 mendekati `1s` saat fase `SIMULATE_DELAY_MS=1000` dibanding rata-rata)
