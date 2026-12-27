# Tugas 6 Keamanan Terdistribusi: JWT, RBAC, dan Propagasi Identitas

Verifikasi konfigurasi keamanan API Gateway pada branch `main` (commit `017a36c`, hasil merge
PR #18 `feat/distributed-security`). Diuji di Windows dengan Docker Desktop oleh
Hoekita Serluis H (42330072) pada 21 Desember 2026. Seluruh skenario lulus.

## Menjalankan

Backend penerbit token (monolit Go) berada di profil `legacy`. `JWT_SECRET` di `.env` harus sama
dengan kunci di `gateway/symmetric-key.json`.

```powershell
copy .env.example .env   # bila .env belum ada
docker compose --profile legacy up -d --build mysql backend api-gateway gateway-entry
docker compose up -d --force-recreate api-gateway gateway-entry
powershell -ExecutionPolicy Bypass -File gateway\tests\security-windows.ps1
```

Akun uji dari `seed.sql` (password `password123`): customer A `budi.santoso@gmail.com`,
customer B `wayan.putra@gmail.com`, admin `admin@nusantara.co.id`.

## Zona rute pada gateway

| Zona | Rute | Syarat | Penolakan |
|---|---|---|---|
| Publik | `POST /api/v1/auth/login`, `GET /api/v1/products` | Tanpa token | - |
| Pelanggan | `GET/POST /api/v1/orders`, `GET /api/v1/orders/{id}`, `GET /api/v1/order-summary/{id}`, `GET /api/v1/auth/me` | JWT valid | 401 |
| Pengelola | `POST /api/v1/products`, `DELETE /api/v1/products/{id}`, `/api/v1/admin/products/*` | JWT valid dengan peran `SUPER_ADMIN` atau `admin` pada klaim `roles` | 403 |

Setiap rute terproteksi memakai `auth/validator` KrakenD (HS256, kunci dari
`/etc/krakend/symmetric-key.json`) dan meneruskan klaim terverifikasi ke backend:

```json
"auth/validator": {
  "alg": "HS256",
  "jwk_local_path": "/etc/krakend/symmetric-key.json",
  "propagate_claims": [["sub", "X-User-ID"], ["role", "X-User-Role"]]
},
"qos/ratelimit/router": {
  "client_max_rate": 10, "client_capacity": 10, "every": "1m",
  "strategy": "header", "key": "X-User-ID"
}
```

Handler Go membaca identitas dari header tersebut tanpa memanggil ulang layanan auth. Contohnya
daftar pesanan: customer hanya mendapat pesanan miliknya sendiri.

```go
func (h *Handler) GetOrders(c fiber.Ctx) error {
	userID, userRole := middleware.GetVerifiedIdentity(c) // X-User-ID, X-User-Role
	if userID == "" {
		return response.Error(c, fiber.StatusUnauthorized, "missing verified identity context", nil)
	}
	orders, err := h.service.GetOrders(userID, userRole, c.Query("status_id"))
	...
}
```

## Hasil pengujian

| Skenario | Kredensial / header | Status | Keterangan |
|---|---|---|---|
| A. Rute publik | Tanpa token | 200 | Katalog produk tampil |
| B. Rute terproteksi tanpa token | Tanpa `Authorization` | 401 | Ditolak di gateway |
| B. Token dimodifikasi | `Bearer <token>rusak` | 401 | Tanda tangan tidak valid |
| C. Rute admin oleh customer | JWT `role: CUSTOMER` | 403 | Ditolak kebijakan RBAC |
| D. Akses sah | JWT customer | 200 | Hanya pesanan milik customer |
| Header spoofing | JWT valid + `X-User-ID: palsu-999` | 200 | Data yang kembali milik pemilik token (`u0000001-...-000000000008`) |
| Isolasi kuota | User A 12 request vs user B 1 request | 429 vs 200 | Kuota dihitung per akun |

Kuota memakai token bucket 10 permintaan per menit per `X-User-ID`, diisi ulang bertahap. Karena itu
request yang ditolak pertama kali bisa jatuh di urutan ke-10 sampai ke-12, tergantung jumlah
request sebelumnya dan jeda antar-pengujian.

## Bukti

| Bukti | Tangkapan layar |
|---|---|
| Status kontainer | ![compose ps](screenshots/s0-compose-ps.png) |
| Payload JWT (`sub`, `role`, `iat`, `exp`) | ![payload](screenshots/s1-payload-jwt.png) |
| A. Publik 200 | ![publik](screenshots/s2-publik-200.png) |
| B. Tanpa token / token rusak 401 | ![401](screenshots/s3-tanpa-token-401.png) |
| C. RBAC 403 | ![403](screenshots/s4-rbac-403.png) |
| D. Akses sah 200 | ![200](screenshots/s5-akses-sah-200.png) |
| Header spoofing | ![spoofing](screenshots/s6-spoofing.png) |
| Isolasi kuota per pengguna | ![kuota](screenshots/s7-kuota-per-user.png) |
| Skrip uji otomatis | ![skrip](screenshots/s8-script-uji.png) |

## Catatan perbaikan

Pada `017a36c`, backend gagal dibangun karena `GetOrderOwnerID` dideklarasikan dua kali di
`backend/internal/logistics/service.go`. Deklarasi ganda dihapus pada commit `a68e835` sebelum
pengujian ini. Daftar akun demo di `README.md` juga disamakan dengan `seed.sql` (commit `2dff3c8`).
