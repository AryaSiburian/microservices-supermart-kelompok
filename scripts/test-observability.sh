#!/usr/bin/env bash
# Script uji end-to-end Observabilitas Nusantara SuperMart (Tugas 8 / Pertemuan 14)
# Skenario: Normal, Lambat (SIMULATE_DELAY_MS=1000), Galat (404 & 5xx SIMULATE_ERROR=true),
# traffic generator multi-menit untuk panel Grafana [5m], korelasi log JSON via trace_id,
# dan verifikasi Jaeger + Prometheus.
#
# Pemakaian:
#   bash scripts/test-observability.sh
#   TRAFFIC_DURATION_SEC=180 bash scripts/test-observability.sh

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

BASE_URL="${BASE_URL:-http://127.0.0.1:8000}"
JAEGER_URL="${JAEGER_URL:-http://127.0.0.1:16686}"
PROM_URL="${PROM_URL:-http://127.0.0.1:9090}"
GRAFANA_URL="${GRAFANA_URL:-http://127.0.0.1:3000}"

PRODUCT_ID="${PRODUCT_ID:-p0000001-0000-0000-0000-000000000001}"
WAREHOUSE_ID="${WAREHOUSE_ID:-w0000001-0000-0000-0000-000000000001}"
TRAFFIC_DURATION_SEC="${TRAFFIC_DURATION_SEC:-180}"

# Kredensial demo dari seed.sql (dipakai bila profil legacy / backend JWT aktif)
AUTH_EMAIL="${AUTH_EMAIL:-admin@nusantara.co.id}"
AUTH_PASSWORD="${AUTH_PASSWORD:-password123}"

step() { printf '\n============================================================\n[%s] %s\n============================================================\n' "$(date +%H:%M:%S)" "$*"; }

set_inventory_mode() {
  local delay_ms="$1"
  local sim_err="$2"
  printf '>> Mengatur inventory-service: SIMULATE_DELAY_MS=%s SIMULATE_ERROR=%s\n' "$delay_ms" "$sim_err"
  SIMULATE_DELAY_MS="$delay_ms" SIMULATE_ERROR="$sim_err" \
    docker compose up -d --no-deps --wait --wait-timeout 60 inventory-service >/dev/null
}

cleanup() {
  # Pastikan inventory-service kembali ke mode normal setelah pengujian selesai/dibatalkan.
  SIMULATE_DELAY_MS=0 SIMULATE_ERROR=false \
    docker compose up -d --no-deps --wait --wait-timeout 60 inventory-service >/dev/null 2>&1 || true
}
trap cleanup EXIT

fetch_jwt_token_if_available() {
  local resp token
  resp=$(curl -sS --max-time 3 -X POST \
    -H 'Content-Type: application/json' \
    -d "{\"email\":\"${AUTH_EMAIL}\",\"password\":\"${AUTH_PASSWORD}\"}" \
    "${BASE_URL}/api/v1/auth/login" 2>/dev/null || true)
  token=$(printf '%s' "$resp" | python3 -c '
import json, sys
try:
    d = json.load(sys.stdin)
    print(d.get("data", {}).get("token", "") or d.get("token", ""))
except Exception:
    pass
' 2>/dev/null || true)
  if [[ -n "$token" ]]; then
    echo "$token"
  fi
}

call_catalog() {
  local label="$1"
  local path="$2"
  local expected_code="$3"
  local out_file="/tmp/obs-resp-$$.json"
  local result code elapsed
  local auth_args=()
  if [[ -n "${JWT_TOKEN:-}" ]]; then
    auth_args=(-H "Authorization: Bearer ${JWT_TOKEN}")
  fi

  result=$(curl -sS --max-time 8 "${auth_args[@]}" \
    -o "$out_file" -w '%{http_code} %{time_total}' \
    "${BASE_URL}${path}")
  code="${result%% *}"
  elapsed="${result##* }"

  printf '  %-24s -> HTTP %s (%.3fs) | %s\n' "$label" "$code" "$elapsed" "$(tr -d '\n' < "$out_file" | cut -c1-140)"
  rm -f "$out_file"

  if [[ "$code" != "$expected_code" ]]; then
    echo "ERROR: $label expected HTTP $expected_code, got $code" >&2
    return 1
  fi
}

step "0. Cek Kesehatan Stack & Token JWT (Opsional)"
docker compose ps
JWT_TOKEN="$(fetch_jwt_token_if_available || true)"
if [[ -n "$JWT_TOKEN" ]]; then
  printf '>> Token JWT berhasil diambil via /api/v1/auth/login (prefix: %s...)\n' "${JWT_TOKEN:0:24}"
else
  printf '>> Rute /api/v1/catalog/products/{id} bersifat publik; backend JWT (profile legacy) tidak wajib aktif.\n'
  printf '   Cara manual ambil JWT bila --profile legacy aktif:\n'
  printf '   curl -s -X POST %s/api/v1/auth/login -H "Content-Type: application/json" -d '\''{"email":"%s","password":"%s"}'\''\n' "$BASE_URL" "$AUTH_EMAIL" "$AUTH_PASSWORD"
fi

step "1. Skenario NORMAL (catalog-service -> inventory-service via gRPC)"
set_inventory_mode 0 false
for i in 1 2 3 4 5; do
  call_catalog "normal-$i" "/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" 200
done

step "2. Skenario LAMBAT (SIMULATE_DELAY_MS=1000 di inventory-service)"
set_inventory_mode 1000 false
for i in 1 2 3; do
  call_catalog "slow-$i" "/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" 200
done

step "3. Skenario GALAT (404 produk/stok tidak ditemukan + 5xx SIMULATE_ERROR=true)"
set_inventory_mode 0 false
call_catalog "error-404-product" "/api/v1/catalog/products/non-existent-product-id" 404
call_catalog "error-404-stock" "/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=non-existent-warehouse" 404

set_inventory_mode 0 true
for i in 1 2 3; do
  call_catalog "error-5xx-$i" "/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" 502
done

step "4. Mengirim Trafik Simulasi Berkelanjutan (${TRAFFIC_DURATION_SEC}s) untuk Panel Grafana [5m]"
# Pembagian 3 fase agar kurva RPS, Error Rate 5xx (%), dan Latensi p95/p99/avg tampak jelas:
# - Fase A (50% waktu): trafik normal + sedikit 404
# - Fase B (25% waktu): trafik lambat (SIMULATE_DELAY_MS=1000) agar p95/p99 melonjak
# - Fase C (25% waktu): trafik error 5xx (SIMULATE_ERROR=true) agar Error Rate 5xx (%) naik
phase_a=$(( TRAFFIC_DURATION_SEC * 50 / 100 ))
phase_b=$(( TRAFFIC_DURATION_SEC * 25 / 100 ))
phase_c=$(( TRAFFIC_DURATION_SEC - phase_a - phase_b ))
[[ $phase_a -lt 15 ]] && phase_a=15
[[ $phase_b -lt 15 ]] && phase_b=15
[[ $phase_c -lt 15 ]] && phase_c=15

send_loop() {
  local name="$1"
  local duration="$2"
  local mode="$3"
  local end=$(( $(date +%s) + duration ))
  local count=0
  printf '>> Fase %s selama %ds...\n' "$name" "$duration"
  while [[ $(date +%s) -lt $end ]]; do
    count=$((count + 1))
    case "$mode" in
      normal)
        if (( count % 10 == 0 )); then
          curl -sS --max-time 6 -o /dev/null "${BASE_URL}/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=non-existent-warehouse" || true
        else
          curl -sS --max-time 6 -o /dev/null "${BASE_URL}/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" || true
        fi
        sleep 0.25
        ;;
      slow)
        curl -sS --max-time 6 -o /dev/null "${BASE_URL}/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" || true
        sleep 0.2
        ;;
      error5xx)
        curl -sS --max-time 6 -o /dev/null "${BASE_URL}/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" || true
        sleep 0.3
        ;;
    esac
  done
  printf '   Selesai fase %s (%d requests dikirim).\n' "$name" "$count"
}

set_inventory_mode 0 false
send_loop "A-Normal" "$phase_a" normal

set_inventory_mode 1000 false
send_loop "B-Slow-1000ms" "$phase_b" slow

set_inventory_mode 0 true
send_loop "C-Error-5xx" "$phase_c" error5xx

# Kembalikan ke mode normal, kirim 1 request fresh pada container aktif untuk korelasi log,
# lalu tunggu satu siklus scrape Prometheus (15s) agar semua metrik terekam.
set_inventory_mode 0 false
call_catalog "post-check-normal" "/api/v1/catalog/products/${PRODUCT_ID}?warehouse_id=${WAREHOUSE_ID}" 200
printf '>> Menunggu 16 detik untuk siklus scrape Prometheus...\n'
sleep 16

step "5. Verifikasi Jaeger Traces (Normal, Lambat, Galat) & Persentase Bottleneck"
python3 - "$JAEGER_URL" <<'PY'
import json, sys, urllib.parse, urllib.request

jaeger = sys.argv[1]

def fetch(path):
    with urllib.request.urlopen(f"{jaeger}{path}", timeout=10) as r:
        return json.load(r).get("data", [])

def analyze(tr):
    procs = {pid: p["serviceName"] for pid, p in tr.get("processes", {}).items()}
    services = set(procs.values())
    spans = tr.get("spans", [])
    if not spans:
        return None
    start = min(s["startTime"] for s in spans)
    end = max(s["startTime"] + s["duration"] for s in spans)
    total_us = max(end - start, 1)
    has_err = any(
        any((t.get("key") == "error" and t.get("value") is True) or (t.get("key") == "otel.status_code" and t.get("value") == "ERROR")
            for t in s.get("tags", []))
        for s in spans
    )
    has_delay = any(s.get("operationName") == "inventory.simulate_delay" for s in spans)
    return (tr["traceID"], start, total_us, spans, procs, services, has_err, has_delay)

def summarize(label, item):
    tid, _, total_us, spans, procs, services, _, _ = item
    print(f"\n[{label}] trace_id={tid} | total={total_us/1000:.2f} ms | spans={len(spans)} | services={sorted(services)}")
    sorted_spans = sorted(spans, key=lambda s: s["duration"], reverse=True)
    for s in sorted_spans[:6]:
        svc = procs.get(s["processID"], "?")
        pct = (s["duration"] / total_us) * 100.0
        print(f"  - {svc:18s} | {s['operationName']:50s} | {s['duration']/1000:8.2f} ms ({pct:5.2f}%)")
    leaf = [s for s in sorted_spans if s["operationName"] in ("inventory.simulate_delay", "inventory.db.check_stock", "catalog.db.get_product")]
    if leaf:
        top = leaf[0]
        svc = procs.get(top["processID"], "?")
        print(f"  => Span leaf terlama: {svc}/{top['operationName']} = {top['duration']/1000:.2f} ms ({top['duration']/total_us*100:.2f}% dari total trace)")

recent = [a for tr in fetch("/api/traces?service=catalog-service&limit=200") if (a := analyze(tr)) and {"catalog-service", "inventory-service"}.issubset(a[5])]
slow_list = [a for tr in fetch("/api/traces?service=catalog-service&minDuration=900ms&limit=10") if (a := analyze(tr)) and {"catalog-service", "inventory-service"}.issubset(a[5])]
err_tags = urllib.parse.quote('{"error":"true"}')
err_list = [a for tr in fetch(f"/api/traces?service=catalog-service&tags={err_tags}&limit=50") if (a := analyze(tr)) and {"catalog-service", "inventory-service"}.issubset(a[5])]

print(f"Trace lintas 2 service ditemukan: recent={len(recent)}, slow={len(slow_list)}, error={len(err_list)}")
if not recent:
    sys.exit("GAGAL: Tidak ditemukan trace yang memuat catalog-service dan inventory-service!")

# Pilih trace normal paling baru (setelah inventory-service kembali normal) untuk korelasi grep log.
normal_recent = sorted([m for m in recent if not m[6] and not m[7]], key=lambda x: x[1], reverse=True)
if not normal_recent:
    sys.exit("GAGAL: Tidak ditemukan trace normal terbaru lintas 2 service!")

summarize("NORMAL (Terbaru)", normal_recent[0])

if slow_list:
    summarize("LAMBAT (SIMULATE_DELAY_MS=1000)", slow_list[0])
else:
    sys.exit("GAGAL: Trace lambat (minDuration=900ms) tidak ditemukan di Jaeger!")

if err_list:
    summarize("GALAT (Error Lintas 2 Service)", err_list[0])
else:
    sys.exit("GAGAL: Trace galat lintas 2 service tidak ditemukan di Jaeger!")

with open("/tmp/obs-trace-id.txt", "w") as f:
    f.write(normal_recent[0][0])
PY

TRACE_ID="$(cat /tmp/obs-trace-id.txt)"
rm -f /tmp/obs-trace-id.txt

step "6. Korelasi Log JSON Lintas Service (grep trace_id=${TRACE_ID})"
echo "--- catalog-service logs ---"
docker compose logs --no-log-prefix catalog-service | grep -F "$TRACE_ID"
echo "--- inventory-service logs ---"
docker compose logs --no-log-prefix inventory-service | grep -F "$TRACE_ID"

step "7. Verifikasi Prometheus Targets & Query RED Grafana [5m]"
python3 - "$PROM_URL" <<'PY'
import json, sys, urllib.parse, urllib.request

prom = sys.argv[1]
with urllib.request.urlopen(f"{prom}/api/v1/targets", timeout=10) as r:
    targets = json.load(r)["data"]["activeTargets"]

all_up = True
for t in targets:
    job = t["labels"].get("job", "?")
    inst = t["labels"].get("instance", "?")
    health = t.get("health", "unknown")
    print(f"  Target {job:20s} ({inst:24s}) -> {health.upper()}")
    if health != "up":
        all_up = False

if not targets or not all_up:
    sys.exit("GAGAL: Ada target Prometheus yang tidak UP!")

queries = {
    "RPS per service": 'sum by (service) (rate(http_requests_total[5m]))',
    "Error Rate 5xx (%)": '(sum(rate(http_requests_total{status=~"5.."}[5m])) or vector(0)) / clamp_min(sum(rate(http_requests_total[5m])), 1e-9) * 100',
    "Latency p95 (s)": 'histogram_quantile(0.95, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))',
    "Latency p99 (s)": 'histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))',
    "Latency avg (s)": 'sum(rate(http_request_duration_seconds_sum[5m])) / clamp_min(sum(rate(http_request_duration_seconds_count[5m])), 1e-9)',
}

print("\nHasil PromQL Panel Grafana [5m]:")
for name, expr in queries.items():
    url = f"{prom}/api/v1/query?query={urllib.parse.quote(expr)}"
    with urllib.request.urlopen(url, timeout=10) as r:
        res = json.load(r)["data"]["result"]
    if not res:
        sys.exit(f"GAGAL: Query '{name}' mengembalikan hasil kosong!")
    formatted = ", ".join(f"{item.get('metric', {})}={float(item['value'][1]):.4f}" for item in res)
    print(f"  - {name:20s}: {formatted}")
PY

step "SELESAI — Semua Skenario Observabilitas Lolos"
printf 'Jaeger UI     : %s\n' "$JAEGER_URL"
printf 'Prometheus UI : %s/targets\n' "$PROM_URL"
printf 'Grafana UI    : %s/d/supermart-observability (login: admin / admin)\n' "$GRAFANA_URL"
