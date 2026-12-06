#!/usr/bin/env bash
# Runs INSIDE one measurement container. No docker startup time in curl timings.
set -euo pipefail
out=/results
n=${ATTEMPTS:-20}
[[ "$n" =~ ^[0-9]+$ && "$n" -ge 20 ]] || { echo 'ATTEMPTS must be >=20'; exit 1; }
mkdir -p "$out"
order=http://order-service:8080/orders/1
delivery=http://logistics-service:8080/shipments/by-order/1
edge=http://gateway-entry:8080/api/v1
product=$edge/products/1
request() {
  curl --http1.1 -sS --max-time 8 -D "$out/last.headers" -o "$out/last.json" \
    -w '%{http_code},%{time_total},%{size_download}' "$1"
}
expect200() { [[ ${1%%,*} == 200 ]] || { echo "Unexpected response: $1" >&2; exit 1; }; }
for _ in 1 2 3; do
  for url in "$order" "$delivery" "$edge/orders/1" "$edge/order-summary/1"; do
    value=$(request "$url"); expect200 "$value"
  done
done
curl -fsS "$order" > "$out/order-raw.json"
curl -fsS "$delivery" > "$out/delivery-raw.json"
curl -fsS "$edge/order-summary/1" > "$out/summary.json"
jq -s '{order_info:.[0],delivery_info:.[1]}' "$out/order-raw.json" "$out/delivery-raw.json" > "$out/unfiltered.json"
jq -e '(.order_info|keys)==["id","order_number","status","total_net_amount"] and
  (.delivery_info|keys)==["current_status","order_id","service_name","tracking_number"]' "$out/summary.json" > /dev/null
jq '{order_info:(.order_info|{id,order_number,status,total_net_amount}),
  delivery_info:(.delivery_info|{order_id,tracking_number,current_status,service_name})}' \
  "$out/unfiltered.json" | jq -S . > "$out/expected.json"
jq -S . "$out/summary.json" | cmp - "$out/expected.json"
# Compact both variants identically: separate filtering gain from whitespace.
raw_bytes=$(jq -cj . "$out/unfiltered.json" | wc -c)
filtered_bytes=$(jq -cj . "$out/summary.json" | wc -c)
jq -n --argjson raw "$raw_bytes" --argjson filtered "$filtered_bytes" \
  '{unfiltered_compact_bytes:$raw,filtered_compact_bytes:$filtered,reduction_percent:(100*($raw-$filtered)/$raw)}' > "$out/payload.json"
printf 'iteration,scenario,status,time_total_s,response_bytes\n' > "$out/measurements.csv"
record() { printf '%s,%s,%s\n' "$1" "$2" "$3" >> "$out/measurements.csv"; }
for ((i=1;i<=n;i++)); do
  # Alternate comparison order to reduce systematic warm-up/order bias.
  if ((i%2)); then scenarios=(direct_order gateway_order sequential aggregate); else scenarios=(aggregate sequential gateway_order direct_order); fi
  for scenario in "${scenarios[@]}"; do
    case "$scenario" in
      direct_order) value=$(request "$order"); expect200 "$value" ;;
      gateway_order) value=$(request "$edge/orders/1"); expect200 "$value" ;;
      aggregate) value=$(request "$edge/order-summary/1"); expect200 "$value" ;;
      sequential)
        a=$(request "$order"); expect200 "$a"
        b=$(request "$delivery"); expect200 "$b"
        value=$(jq -nr --arg a "$a" --arg b "$b" \
          '($a|split(",")) as $x|($b|split(",")) as $y|
          "200,\(($x[1]|tonumber)+($y[1]|tonumber)),\(($x[2]|tonumber)+($y[2]|tonumber))"') ;;
    esac
    record "$i" "$scenario" "$value"
  done
done
# Same client IP, one initially full token bucket; use this route only now.
for _ in 1 2 3 4 5; do
  value=$(request "$product"); expect200 "$value"
  printf '%s\n' "$value" >> "$out/rate-primer.txt"
done
before=$(curl -fsS http://catalog-service:8080/metrics | awk '{print $2}')
for ((i=1;i<=n;i++)); do
  value=$(request "$product")
  [[ ${value%%,*} == 429 ]] || { echo "Expected overflow 429, got $value"; exit 1; }
  grep -qi '^Retry-After: 60' "$out/last.headers"
  record "$i" rejected "$value"
done
cp "$out/last.headers" "$out/rejected.headers"
after=$(curl -fsS http://catalog-service:8080/metrics | awk '{print $2}')
[[ "$before" == "$after" ]]
jq -n --argjson before "$before" --argjson after "$after" --argjson n "$n" \
  '{rejected_requests:$n,catalog_requests_before:$before,catalog_requests_after:$after,downstream_delta:($after-$before)}' > "$out/protection.json"
# Client-supplied IP headers must not create a fresh quota at the trusted edge.
code=$(curl -sS -o /dev/null -w '%{http_code}' -H 'X-Gateway-Client-IP: 198.51.100.99' -H 'X-Forwarded-For: 198.51.100.99' "$product")
[[ "$code" == 429 ]]
jq -Rn '[inputs|split(",")]|.[1:]|map({iteration:(.[0]|tonumber),scenario:.[1],status:(.[2]|tonumber),seconds:(.[3]|tonumber),bytes:(.[4]|tonumber)})|
 group_by(.scenario)|map({scenario:.[0].scenario,n:length,statuses:(map(.status)|unique),mean_ms:((map(.seconds)|add)/length*1000),mean_response_bytes:((map(.bytes)|add)/length)})' \
 "$out/measurements.csv" > "$out/summary-stats.json"
date -u '+%Y-%m-%dT%H:%M:%SZ' > "$out/measured-at.txt"
curl --version | head -1 > "$out/curl-version.txt"
cat "$out/summary-stats.json" "$out/payload.json" "$out/protection.json"
