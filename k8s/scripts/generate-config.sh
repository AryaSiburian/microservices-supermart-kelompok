#!/usr/bin/env bash
# Membuat manifes ConfigMap/Secret dari berkas sumber yang sudah ada di repo,
# supaya isi krakend.json, kunci JWK, dan skrip SQL tidak disalin manual.
# Jalankan dari root repo:  bash k8s/scripts/generate-config.sh
# Hasil: k8s/03-gateway-config.yaml, k8s/04-mysql-initdb.yaml, k8s/05-order-db-initdb.yaml
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="$ROOT/k8s"
NS=supermart-k8s
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Normalisasi CRLF -> LF (checkout di Windows) agar data ConfigMap rapi.
lf() { tr -d '\r' < "$1" > "$TMP/$2"; }

lf "$ROOT/gateway/krakend.json"                         krakend.json
lf "$ROOT/gateway/symmetric-key.json"                   symmetric-key.json
lf "$ROOT/db.sql"                                       01-db.sql
lf "$ROOT/seed.sql"                                     02-seed.sql
lf "$ROOT/deployment/gateway/03-demo-fixture.sql"       03-demo-fixture.sql
lf "$ROOT/deployment/docker/init-scripts/order/init.sql" init.sql

{
  echo "# DIBUAT OTOMATIS oleh k8s/scripts/generate-config.sh dari gateway/krakend.json"
  echo "# dan gateway/symmetric-key.json. Jangan diedit manual."
  kubectl create configmap krakend-config -n "$NS" \
    --from-file=krakend.json="$TMP/krakend.json" --dry-run=client -o yaml
  echo "---"
  kubectl create secret generic gateway-jwk -n "$NS" \
    --from-file=symmetric-key.json="$TMP/symmetric-key.json" --dry-run=client -o yaml
} > "$OUT/03-gateway-config.yaml"

{
  echo "# DIBUAT OTOMATIS oleh k8s/scripts/generate-config.sh dari db.sql, seed.sql,"
  echo "# dan deployment/gateway/03-demo-fixture.sql (urutan sama dengan Compose)."
  kubectl create configmap mysql-initdb -n "$NS" \
    --from-file=01-db.sql="$TMP/01-db.sql" \
    --from-file=02-seed.sql="$TMP/02-seed.sql" \
    --from-file=03-demo-fixture.sql="$TMP/03-demo-fixture.sql" \
    --dry-run=client -o yaml
} > "$OUT/04-mysql-initdb.yaml"

{
  echo "# DIBUAT OTOMATIS oleh k8s/scripts/generate-config.sh dari"
  echo "# deployment/docker/init-scripts/order/init.sql."
  kubectl create configmap order-db-initdb -n "$NS" \
    --from-file=init.sql="$TMP/init.sql" --dry-run=client -o yaml
} > "$OUT/05-order-db-initdb.yaml"

echo "OK: 03-gateway-config.yaml, 04-mysql-initdb.yaml, 05-order-db-initdb.yaml"
