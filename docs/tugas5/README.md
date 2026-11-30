# Tugas 5 API Gateway SuperMart

Melengkapi konfigurasi Order + Logistics pada `origin/main` e8135dd:
provider yang dapat dibangun, filter payload agregasi, bukti isolasi jaringan,
graceful degradation, rate limiting, dan pengukuran 20 percobaan per metode.
Pekerjaan ini berada di branch lokal `feat/gateway-payload-testing`.

## Menjalankan layanan

Dari root repositori, dengan Docker Engine dan Compose:

```bash
docker compose up -d --build --wait gateway-entry
docker compose ps
curl -i http://localhost:8000/api/v1/products/1
curl -i http://localhost:8000/api/v1/orders/1
curl -i http://localhost:8000/api/v1/order-summary/1
```

Enam layanan harus healthy. Hanya entry gateway dipublikasikan pada
`127.0.0.1:8000`. Catalog, Order, Logistics, KrakenD, dan MySQL tidak memiliki
host binding. Port 8080/8081 milik aplikasi lain di laptop bukan provider stack ini.
`expose` mendokumentasikan port internal; isolasi dari host berasal dari tidak
adanya `ports` pada provider. Anggota network Docker dan administrator host tetap
dapat mengakses jaringan internal; ini bukan batas keamanan terhadap root host.

Fixture demo `1` dibuat dari seed asli dalam
`deployment/gateway/03-demo-fixture.sql`, tanpa mengganti schema bisnis.
Compose memakai project dan volume `supermart-tugas5`, terpisah dari stack lama.
Jika volume project ini sudah ada sebelum fixture ditambahkan, jalankan seed
tambahan secara idempoten:

```bash
docker compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" mysql -u "$MYSQL_USER" "$MYSQL_DATABASE"' < deployment/gateway/03-demo-fixture.sql
```

Monolit dan frontend tersedia melalui profil opsional `legacy` dan bukan
bagian pengukuran. Rute login yang dipertahankan memerlukan profil tersebut;
login dan UI tidak termasuk validasi Tugas 5. Default tidak membangun keduanya.
Menghentikan stack tanpa menghapus database: `docker compose down`.

## Rute dan payload

| Rute publik | Provider dan path internal |
|---|---|
| `/api/v1/products/{id}` | Catalog `/products/{id}` |
| `/api/v1/orders/{id}` | Order `/orders/{id}` |
| `/api/v1/order-summary/{order_id}` | Order `/orders/{order_id}` dan Logistics `/shipments/by-order/{order_id}` |

Agregasi KrakenD melakukan fan-out paralel bawaan; tidak memakai `sequential`.
`allow` membatasi `order_info` pada `id`, `order_number`, `status`,
`total_net_amount`; `delivery_info` pada `order_id`, `tracking_number`,
`current_status`, `service_name`. Kalkulasi harga dan status tetap di provider.
Respons aktual fixture:

```json
{"delivery_info":{"current_status":"DELIVERED","order_id":"1","service_name":"Instant Courier","tracking_number":"GW-GOSEND-0001"},"order_info":{"id":"1","order_number":"ORD-GATEWAY-001","status":"COMPLETED","total_net_amount":95000.00}}
```

HTTP 200 dengan `X-Krakend-Completed: false` menandai hasil parsial; klien harus
memeriksa header dan keberadaan kelompok data. Saat satu provider dihentikan,
kelompok lainnya tetap tersedia. Provider yang dipause menguji timeout, bukan
sekadar koneksi ditolak: batas endpoint 3 s, respons parsial terukur 2,551831 s.
Setelah dipulihkan, header kembali `true`. HTTP 200 saja tidak membuktikan
seluruh agregasi lengkap.

## Rate limit dan identitas

Rute produk menggunakan token bucket per identitas: laju 5 token/menit,
kapasitas burst 5. Token diisi ulang berkelanjutan; ini bukan fixed window yang
mereset setiap pergantian menit. KrakenD memakai kunci `X-Gateway-Client-IP`.
Entry Nginx menimpa header itu dan header IP lain dengan alamat peer sebenarnya,
sehingga IP yang dikirim pengguna tidak dapat mengganti kuota. KrakenD hanya
tersedia pada network internal dan harus tetap demikian.

Nginx menambahkan `Retry-After: 60` hanya pada 429. Nilai konservatif ini
memberikan waktu hingga satu bucket terisi penuh, bukan prediksi sisa token
persis. Pembatasan dijalankan KrakenD, bukan Nginx. Kuota hanya diterapkan pada
rute produk, bukan semua endpoint. CORS mengekspos `Retry-After` dan
`X-Krakend-Completed` untuk origin yang diizinkan.

Pengguna di balik NAT berbagi IP dan bisa berbagi kuota; pada Docker, NAT juga
dapat menyatukan identitas host. Produksi sebaiknya memakai identitas pengguna
atau API key yang diverifikasi, dengan batas IP tambahan bila diperlukan.
Jangan langsung mempercayai header identitas arbitrer dari klien. Pembatasan
in-memory bersifat per instance dan hilang saat restart; ini bukan kuota global
lintas replika.

## Pengujian lengkap dan pengukuran ulang

Memerlukan Bash, curl, jq, dan Docker pada host. Dari root:

```bash
bash gateway/tests/run.sh
```

Hasil default disimpan di
`~/Downloads/Laporan Tugas 5/hasil-uji/YYYYMMDD-HHMMSS/`.
Direktori hasil juga boleh diberikan sebagai argumen pertama. Direktori yang
telah berisi `measurements.csv` ditolak agar bukti lama tidak tertimpa.
`ATTEMPTS=30 bash gateway/tests/run.sh` menambah ukuran sampel; minimum 20.

Skrip membangun/memulai stack ini, menghentikan Order dan Logistics bergantian,
mem-pause Logistics, memulihkan keduanya melalui trap, memeriksa isi JSON serta
header kelengkapan, dan memeriksa tidak ada binding provider. Untuk demonstrasi
isolasi, salinan sementara Order dipublikasikan pada port host 18081 yang harus
kosong, dibuktikan HTTP 200, kemudian dihapus dan dibuktikan curl exit 7.
Port itu hanya baseline terkontrol, bukan port layanan aktif setelah gateway.
Container baseline selalu dibersihkan. Tidak ada volume yang dihapus.

Pengukuran dijalankan dalam **satu container klien sementara** pada network
privat yang sama. Metodenya `curl --http1.1 -w time_total`, koneksi baru per
panggilan, 3 pemanasan per jalur yang dikecualikan, 20 sampel per metode,
urutan pasangan dibalik bergantian. Tidak ada injeksi delay atau cache respons.
Waktu startup Docker, parsing jq, dan penulisan file tidak dimasukkan.
Metode sequential menjumlahkan `time_total` dua curl berurutan; metode agregasi
mengukur satu permintaan lengkap, termasuk kedua proxy. Ini membandingkan
jalur pada satu host, tanpa TLS, WAN, atau host port mapping; hasilnya bukan
benchmark Internet maupun uji kapasitas konkuren.

Gateway direstart sebelum pengukuran agar bucket baru, termasuk ketika Docker
menggunakan ulang IP container pengujian sebelumnya. Setelah memenuhi bucket
dengan 5 keberhasilan, 20 permintaan cepat berikutnya
harus 429 dan memiliki Retry-After. Counter internal Catalog sebelum dan
sesudah burst harus sama. Counter mengabaikan healthcheck dan scrape metrics;
delta nol menunjukkan request yang ditolak tidak memasuki handler data dan
tidak memicu query data tambahan. Healthcheck masih boleh melakukan ping DB.
Pemalsuan header IP diuji terpisah dan harus tetap ditolak.

Berkas hasil utama: `measurements.csv`, `summary-stats.json`, `payload.json`,
`protection.json`, `*.headers`, `*.json`, `*.time`, versi alat, timestamp, dan
checksum sumber. Ukuran payload dinormalisasi dengan JSON compact pada kedua
varian, termasuk nama grup yang sama, agar pengurangan bukan akibat whitespace.

Validasi Go terpisah, tanpa Go terpasang di host:

```bash
docker run --rm -v "$PWD/services:/src:ro" -w /src golang:1.25-alpine sh -c 'go test ./... && go vet ./... && go build ./...'
```

## Hasil aktual 30 November 2026

Data mentah tersimpan di `results/20261130/measurements.csv`; 100 baris data,
masing-masing 20 per metode, seluruh status sesuai harapan.

| Metode | Permintaan klien per sampel | Rata-rata ms | Status |
|---|---:|---:|---:|
| Langsung Order | 1 | 1,37665 | 200 |
| Order via gateway | 1 | 2,00735 | 200 |
| Order lalu Logistics | 2 | 2,42550 | 200 |
| Agregasi Order + Logistics | 1 | 1,94305 | 200 |
| Di atas kuota | 1 | 0,86120 | 429 |

Overhead rute tunggal 0,63070 ms. Agregasi mengurangi rata-rata durasi
0,48245 ms atau 19,89% terhadap dua panggilan sequential pada mesin ini.
Payload agregasi sebelum filter 545 byte, sesudahnya 237 byte, turun 56,51%.
20 penolakan tidak menambah counter Catalog (29 menjadi 29).
Angka ini satu run lokal dan bukan jaminan performa di mesin lain.

## Audit arsitektur dan batas implementasi

`compose-before.yml.txt` adalah salinan riwayat nyata
`git show 60b214c^1:docker-compose.yml` (a3386be, 17 November 2026).
MySQL 3306, monolit 3000, dan frontend 4200 diekspos ke host. Binding default
membuka lebih banyak permukaan jaringan; klien terikat alamat tiap layanan,
sedangkan CORS dan perubahan origin tersebar. CORS bukan autentikasi atau
firewall, sehingga menutup origin saja tidak menutup akses langsung.
Default sekarang hanya memublikasikan satu port loopback 8000.

North-South: klien -> Nginx entry -> KrakenD -> provider melalui HTTP/JSON.
MySQL dan provider berada pada network privat. East-West berarti komunikasi
internal antarlayanan; pada milestone terdahulu Order -> Inventory melalui
gRPC dan pesan melalui RabbitMQ ditempatkan di jalur privat, tanpa melewati
gateway publik. **Stack Tugas 5 ini hanya menjalankan adapter baca HTTP dan
MySQL**; tidak mengklaim gRPC/RabbitMQ ikut berjalan atau menerjemahkan REST
ke gRPC. Adapter masih memakai database legacy bersama, belum dekomposisi
database-per-service. Referensi gRPC SuperMart berada pada branch Tugas 2;
broker MedCore terpisah dan tidak termasuk implementasi ini.

KrakenD dipilih karena routing, fan-out, filter, dan limiter bersifat deklaratif.
Nginx terbatas pada penyampaian identitas peer dan header kontrol respons.
Gateway tidak menulis order, menghitung stok, atau melakukan query SQL.
Deploy saat ini satu instance sehingga masih memiliki SPOF. Mitigasi produksi
yang belum diterapkan: beberapa replika entry dan KrakenD di belakang load
balancer, healthcheck, konfigurasi seragam, rollout bertahap, dan strategi
kuota terdistribusi agar menambah replika tidak menggandakan kuota efektif.
Menggandakan KrakenD saja tidak menghilangkan SPOF Nginx.

## Referensi

- Panduan Penugasan Pertemuan 9 - Implementasi API Gateway, Tugas 5, halaman 3-8.
- [KrakenD 2.6 aggregation](https://www.krakend.io/docs/v2.6/endpoints/response-manipulation/).
- [KrakenD data manipulation](https://www.krakend.io/docs/backends/data-manipulation/).
- [KrakenD 2.6 token bucket](https://www.krakend.io/docs/v2.6/throttling/token-bucket/).
