#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
command -v jq >/dev/null
root=$PWD
out=${1:-"$HOME/Downloads/Laporan Tugas 5/hasil-uji/$(date +%Y%m%d-%H%M%S)"}
mkdir -p "$out"
out=$(cd "$out" && pwd)
if [[ -e "$out/measurements.csv" ]]; then
  echo "Choose a new output directory; measurements.csv already exists in $out" >&2
  exit 1
fi
docker compose config --quiet
docker compose up -d --build --wait --wait-timeout 150 gateway-entry
cleanup() {
  docker compose unpause logistics-service >/dev/null 2>&1 || true
  docker compose start order-service logistics-service >/dev/null 2>&1 || true
  [[ -z ${baseline:-} ]] || docker rm -f "$baseline" >/dev/null 2>&1 || true
}
trap cleanup EXIT
docker compose ps > "$out/containers.txt"
docker compose config > "$out/compose-resolved.yml"
docker compose exec -T api-gateway krakend check -c /etc/krakend/krakend.json > "$out/krakend-check.txt" 2>&1
docker compose exec -T gateway-entry nginx -t > "$out/nginx-check.txt" 2>&1
base=http://127.0.0.1:8000/api/v1
probe() {
  local name=$1 url=$2
  curl --http1.1 -sS --max-time 8 -D "$out/$name.headers" -o "$out/$name.json" \
    -w '%{http_code},%{time_total}\n' "$url" | tee "$out/$name.time"
  grep -q '^200,' "$out/$name.time"
}
probe product "$base/products/1"
jq -e '.id=="1" and .base_price==95000' "$out/product.json" >/dev/null
probe order "$base/orders/1"
probe aggregate "$base/order-summary/1"
jq -e '.order_info.id==.delivery_info.order_id and .delivery_info.tracking_number=="GW-GOSEND-0001"' "$out/aggregate.json" >/dev/null
for failed in logistics order; do
  docker compose stop "$failed-service"
  probe "partial-$failed" "$base/order-summary/1"
  grep -qi '^X-Krakend-Completed: false' "$out/partial-$failed.headers"
  if [[ $failed == logistics ]]; then
    jq -e 'has("order_info") and (has("delivery_info")|not)' "$out/partial-$failed.json" >/dev/null
  else
    jq -e 'has("delivery_info") and (has("order_info")|not)' "$out/partial-$failed.json" >/dev/null
  fi
  docker compose start "$failed-service"
  docker compose up -d --wait --wait-timeout 60 "$failed-service"
done
docker compose pause logistics-service
probe timeout "$base/order-summary/1"
grep -qi '^X-Krakend-Completed: false' "$out/timeout.headers"
awk -F, '{if ($2<2.5 || $2>6) exit 1}' "$out/timeout.time"
jq -e 'has("order_info") and (has("delivery_info")|not)' "$out/timeout.json" >/dev/null
docker compose unpause logistics-service
for _ in {1..60}; do
  health=$(docker inspect "$(docker compose ps -q logistics-service)" --format '{{.State.Health.Status}}')
  [[ "$health" == healthy ]] && break
  sleep 1
done
[[ "$health" == healthy ]]
probe recovered "$base/order-summary/1"
grep -qi '^X-Krakend-Completed: true' "$out/recovered.headers"
# Assert no permanent provider/DB host bindings, regardless of other projects' ports.
for service in catalog-service order-service logistics-service mysql api-gateway; do
  docker inspect "$(docker compose ps -q "$service")" | jq -e '.[0].HostConfig.PortBindings|(.==null or length==0)' >/dev/null
done
network=$(docker inspect "$(docker compose ps -q order-service)" | jq -r '.[0].NetworkSettings.Networks|keys[0]')
# Controlled historical exposure, on an otherwise unused temporary port.
baseline="supermart-tugas5-baseline-$$"
image=$(docker inspect "$(docker compose ps -q order-service)" --format '{{.Config.Image}}')
docker run -d --name "$baseline" --network "$network" -p 127.0.0.1:18081:8080 \
  -e MYSQL_HOST=mysql -e MYSQL_DATABASE=nusantara_db -e MYSQL_USER=nusantara_user \
  -e MYSQL_PASSWORD=nusantara_secret "$image" >/dev/null
for _ in {1..30}; do curl -fsS http://127.0.0.1:18081/healthz >/dev/null 2>&1 && break; sleep 0.2; done
curl -fsS -i http://127.0.0.1:18081/orders/1 > "$out/direct-before.txt"
docker rm -f "$baseline" >/dev/null
baseline=''
if curl -sS --max-time 2 http://127.0.0.1:18081/orders/1 > "$out/direct-after.txt" 2>&1; then
  echo 'Temporary provider is still exposed' >&2; exit 1
else
  status=$?; echo "curl_exit=$status" >> "$out/direct-after.txt"; [[ $status == 7 ]]
fi
docker build -t supermart-tugas5-measure "$root/gateway/tests"
# Start with a full, known bucket even if Docker reuses a prior client IP.
docker compose restart api-gateway
docker compose up -d --wait --wait-timeout 60 api-gateway
docker run --rm --user "$(id -u):$(id -g)" --network "$network" \
  -e ATTEMPTS="${ATTEMPTS:-20}" -v "$root/gateway/tests:/work:ro" -v "$out:/results" \
  supermart-tugas5-measure /work/measure.sh | tee "$out/measurement.log"
docker version --format '{{.Server.Version}}' > "$out/docker-version.txt"
git rev-parse HEAD > "$out/base-commit.txt"
git diff --stat > "$out/working-changes.txt"
find services gateway deployment/gateway -type f -not -path '*/results/*' -print0 | sort -z | xargs -0 sha256sum > "$out/source-sha256.txt"
sha256sum docker-compose.yml >> "$out/source-sha256.txt"
printf 'Functional, payload, isolation, degradation, timeout and rate tests passed.\nResults: %s\n' "$out"
