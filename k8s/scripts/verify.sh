#!/usr/bin/env bash
# Pengumpulan bukti Tugas 7. Setiap langkah dicetak beserta perintahnya agar
# tangkapan layar terminal memperlihatkan perintah + output asli.
# Prasyarat: kluster lokal aktif, addon ingress aktif, manifes sudah di-apply,
# dan supermart.local dapat dijangkau (lihat INGRESS_URL).
#
#   INGRESS_URL=http://$(minikube ip) bash k8s/scripts/verify.sh 2>&1 | tee bukti.txt
#   # WSL/Docker driver: jalankan "minikube tunnel" lalu INGRESS_URL=http://127.0.0.1
set -uo pipefail

NS=supermart-k8s
URL="${INGRESS_URL:-http://$(minikube ip 2>/dev/null || echo 127.0.0.1)}"
H="Host: supermart.local"
ADMIN_EMAIL="${ADMIN_EMAIL:-admin@nusantara.co.id}"          # SUPER_ADMIN di seed.sql
CUST_EMAIL="${CUST_EMAIL:-wayan.putra@gmail.com}"            # CUSTOMER di seed.sql
PASS="${DEMO_PASSWORD:-password123}"                          # sesuai README.md

step() { printf '\n===== %s =====\n' "$*"; }
run()  { printf '$ %s\n' "$*"; eval "$@"; }

step "0. Validasi manifes (client-side)"
run "kubectl apply --dry-run=client -f k8s/"

step "1. Status objek, PVC, Ingress"
run "kubectl get all,pvc,ingress -n $NS -o wide"
run "kubectl get svc -n $NS -o custom-columns=NAME:.metadata.name,TYPE:.spec.type,PORTS:.spec.ports[*].port"

step "2. DNS internal kluster (CoreDNS)"
run "kubectl run dns-check -n $NS --rm -i --restart=Never --image=busybox:1.36 -- sh -c 'nslookup mysql-svc; nslookup gateway-svc; nslookup rabbitmq-svc; nc -zv rabbitmq-svc 5672; wget -qO- http://catalog-svc:8080/healthz; wget -qO- http://backend:3000/api/v1/health'"

step "3a. Login -> 200 + JWT"
ADMIN_TOKEN=$(curl -s -H "$H" -H 'Content-Type: application/json' \
  -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$PASS\"}" "$URL/api/v1/auth/login" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
CUST_TOKEN=$(curl -s -H "$H" -H 'Content-Type: application/json' \
  -d "{\"email\":\"$CUST_EMAIL\",\"password\":\"$PASS\"}" "$URL/api/v1/auth/login" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
run "curl -si -H '$H' -H 'Content-Type: application/json' -d '{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$PASS\"}' $URL/api/v1/auth/login | head -n 15"
echo "ADMIN_TOKEN=${ADMIN_TOKEN:0:25}...  CUST_TOKEN=${CUST_TOKEN:0:25}..."

step "3b. Tanpa token -> 401"
run "curl -si -H '$H' $URL/api/v1/auth/me | head -n 1"

step "3c. CUSTOMER ke rute admin -> 403 (RBAC)"
run "curl -si -X POST -H '$H' -H 'Authorization: Bearer $CUST_TOKEN' -H 'Content-Type: application/json' -d '{}' $URL/api/v1/products | head -n 1"

step "3d. Agregasi paralel order-summary"
run "curl -si -H '$H' -H 'Authorization: Bearer $ADMIN_TOKEN' $URL/api/v1/order-summary/1"

step "3e. Rate limit -> 429 (rute produk: 5 token/menit per IP)"
run "for i in \$(seq 1 8); do curl -s -o /dev/null -w '%{http_code} ' -H '$H' $URL/api/v1/products; done; echo"

step "4. Self-healing Pod layanan (replicas: 2)"
run "kubectl get pods -n $NS -l app=backend"
VICTIM=$(kubectl get pods -n $NS -l app=backend -o jsonpath='{.items[0].metadata.name}')
run "kubectl delete pod $VICTIM -n $NS --wait=false"
run "for i in \$(seq 1 10); do curl -s -o /dev/null -w '%{http_code} ' -H '$H' $URL/api/v1/health; sleep 1; done; echo"
run "kubectl get pods -n $NS -l app=backend"

step "5. Persistensi PVC MySQL setelah Pod DB dihapus"
SQL_AUTH='mysql -uroot -p"$MYSQL_ROOT_PASSWORD" nusantara_db'
run "kubectl exec -n $NS deploy/mysql -- sh -c '$SQL_AUTH -e \"CREATE TABLE IF NOT EXISTS k8s_persistence_probe (id INT AUTO_INCREMENT PRIMARY KEY, note VARCHAR(64), created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP); INSERT INTO k8s_persistence_probe(note) VALUES (\\\"sebelum-delete-pod\\\"); SELECT * FROM k8s_persistence_probe; SELECT COUNT(*) AS total_orders FROM orders;\"'"
run "kubectl delete pod -n $NS -l app=mysql"
run "kubectl wait -n $NS --for=condition=Ready pod -l app=mysql --timeout=180s"
run "kubectl get pods -n $NS -l app=mysql"
run "kubectl exec -n $NS deploy/mysql -- sh -c '$SQL_AUTH -e \"SELECT * FROM k8s_persistence_probe; SELECT COUNT(*) AS total_orders FROM orders;\"'"
run "kubectl get pvc -n $NS"
