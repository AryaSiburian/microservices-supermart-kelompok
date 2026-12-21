# Uji keamanan Tugas 6 (JWT, RBAC, propagasi identitas, kuota per pengguna)
# untuk Windows PowerShell 5.1+ tanpa Bash/jq.
#
# Prasyarat: stack berjalan dari branch main dengan profil legacy (backend auth):
#   docker compose --profile legacy up -d --build mysql backend api-gateway gateway-entry
# Jalankan dari root repositori:
#   powershell -ExecutionPolicy Bypass -File gateway\tests\security-windows.ps1
#
# Akun demo dari seed.sql (password: password123):
#   Customer A: budi.santoso@gmail.com   Customer B: wayan.putra@gmail.com

$ErrorActionPreference = 'Continue'
$base = 'http://127.0.0.1:8000/api/v1'
$results = New-Object System.Collections.ArrayList

function Add-Result {
    param([string]$Scenario, [string]$Expected, [string]$Actual, [bool]$Passed)
    $label = 'GAGAL'
    if ($Passed) { $label = 'LULUS' }
    [void]$results.Add([pscustomobject]@{ Skenario = $Scenario; Diharapkan = $Expected; Didapat = $Actual; Hasil = $label })
    Write-Host ("[{0}] {1}: diharapkan {2}, didapat {3}" -f $label, $Scenario, $Expected, $Actual)
}

# Mengembalikan kode status HTTP saja. Argumen tambahan diteruskan ke curl.exe.
function Get-Status {
    param([string]$Url, [string[]]$Extra = @())
    $code = & curl.exe -s -o NUL -w '%{http_code}' @Extra $Url
    return [int]$code
}

function Get-Token {
    param([string]$Email)
    $body = '{"email":"' + $Email + '","password":"password123"}'
    $res = Invoke-RestMethod -Method Post -Uri "$base/auth/login" -ContentType 'application/json' -Body $body
    return $res.data.token
}

# Membaca klaim JWT (bagian payload, base64url) tanpa memverifikasi tanda tangan.
function Get-Claims {
    param([string]$Token)
    $p = $Token.Split('.')[1].Replace('-', '+').Replace('_', '/')
    while ($p.Length % 4) { $p += '=' }
    return ([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($p)) | ConvertFrom-Json)
}

try {
    Write-Host '== Membuat ulang gateway (konfigurasi terbaru dan kuota rate limit penuh)'
    docker compose up -d --force-recreate --wait api-gateway gateway-entry
    if ($LASTEXITCODE -ne 0) { throw 'Gateway tidak healthy. Pastikan port 8000 tidak dipakai aplikasi lain.' }

    $tokA = Get-Token 'budi.santoso@gmail.com'
    $tokB = Get-Token 'wayan.putra@gmail.com'
    if (-not $tokA -or -not $tokB) { throw 'Login gagal. Pastikan backend (profil legacy) berjalan dan JWT_SECRET di .env sesuai.' }
    $claimsA = Get-Claims $tokA
    Write-Host ("Klaim token A: sub={0}, role={1}, exp={2}" -f $claimsA.sub, $claimsA.role, $claimsA.exp)
    $authA = @('-H', "Authorization: Bearer $tokA")

    # Skenario A: rute publik tanpa token
    $s = Get-Status "$base/products"
    Add-Result 'A. Publik tanpa token' '200' $s ($s -eq 200)

    # Skenario B: rute terproteksi tanpa token dan dengan token dimodifikasi
    $s = Get-Status "$base/orders"
    Add-Result 'B1. Terproteksi tanpa token' '401' $s ($s -eq 401)
    $s = Get-Status "$base/orders" @('-H', "Authorization: Bearer ${tokA}rusak")
    Add-Result 'B2. Token dimodifikasi' '401' $s ($s -eq 401)

    # Skenario C: rute admin dengan token customer
    $s = Get-Status "$base/admin/products" @('-X', 'POST', '-H', "Authorization: Bearer $tokA", '-H', 'Content-Type: application/json', '-d', '{}')
    Add-Result 'C. Rute admin oleh customer' '403' $s ($s -eq 403)

    # Skenario D: rute terproteksi dengan token sah
    $s = Get-Status "$base/orders" $authA
    Add-Result 'D. Token sah sesuai peran' '200' $s ($s -eq 200)

    # Header spoofing: X-User-ID palsu harus ditimpa klaim sub dari token
    $raw = & curl.exe -s "$base/auth/me" -H "Authorization: Bearer $tokA" -H 'X-User-ID: palsu-999'
    $me = $null
    try { $me = $raw | ConvertFrom-Json } catch { }
    $seenId = ''
    if ($me -and $me.data -and $me.data.user) { $seenId = $me.data.user.id }
    Add-Result 'Spoofing X-User-ID: palsu-999' "user $($claimsA.sub)" "user $seenId" ($seenId -eq $claimsA.sub)

    # Isolasi kuota: user A dibanjiri sampai 429, user B tetap 200
    $codesA = @()
    for ($i = 1; $i -le 12; $i++) { $codesA += (Get-Status "$base/auth/me" $authA) }
    $codeB = Get-Status "$base/auth/me" @('-H', "Authorization: Bearer $tokB")
    $hit429 = @($codesA | Where-Object { $_ -eq 429 }).Count -gt 0
    Add-Result 'Kuota: user A (12 request)' 'ada 429' ($codesA -join ',') $hit429
    Add-Result 'Kuota: user B setelah A diblokir' '200' $codeB ($codeB -eq 200)
}
catch {
    Write-Host "Berhenti: $_"
    Add-Result 'Eksekusi' '-' "$_" $false
}

$results | Format-Table -AutoSize
if (@($results | Where-Object { $_.Hasil -ne 'LULUS' }).Count -gt 0) { exit 1 }
exit 0
