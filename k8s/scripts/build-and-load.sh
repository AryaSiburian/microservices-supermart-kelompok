#!/usr/bin/env bash
# Build 5 image multi-stage (Tugas 4) lalu muat ke node kluster lokal.
# Manifes memakai imagePullPolicy: Never, jadi nama:tag di bawah HARUS sama
# persis dengan field image: di k8s/3*.yaml.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CLUSTER="${CLUSTER:-minikube}"

docker build -t supermart-backend:latest        "$ROOT/backend"
docker build -t supermart-inventory-grpc:latest -f "$ROOT/backend/Dockerfile.inventory-grpc" "$ROOT/backend"
docker build -t supermart-catalog:latest        -f "$ROOT/services/catalog/Dockerfile"   "$ROOT/services"
docker build -t supermart-order:latest          -f "$ROOT/services/order/Dockerfile"     "$ROOT/services"
docker build -t supermart-logistics:latest      -f "$ROOT/services/logistics/Dockerfile" "$ROOT/services"

IMAGES=(
  supermart-backend:latest
  supermart-inventory-grpc:latest
  supermart-catalog:latest
  supermart-order:latest
  supermart-logistics:latest
)

case "$CLUSTER" in
  minikube) for i in "${IMAGES[@]}"; do minikube image load "$i"; done; minikube image ls | grep supermart ;;
  kind)     for i in "${IMAGES[@]}"; do kind load docker-image "$i" --name "${KIND_NAME:-kind}"; done ;;
  k3d)      k3d image import "${IMAGES[@]}" -c "${K3D_NAME:-supermart}" ;;
  *) echo "CLUSTER tidak dikenal: $CLUSTER" >&2; exit 1 ;;
esac

docker images --format 'table {{.Repository}}:{{.Tag}}\t{{.Size}}' | grep -E 'REPOSITORY|^supermart-'
