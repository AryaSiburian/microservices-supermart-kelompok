# Uji Observabilitas Nusantara SuperMart (Tugas 8 / Pertemuan 14) untuk Windows PowerShell 5.1+
# Versi PowerShell dari scripts/test-observability.sh (tanpa bash dan python3).
#
# Pemakaian (dari folder root repo, setelah `docker compose up -d --build --wait`):
#   powershell -ExecutionPolicy Bypass -File scripts\test-observability.ps1
#   powershell -ExecutionPolicy Bypass -File scripts\test-observability.ps1 -TrafficSeconds 120

param([int]$TrafficSeconds = 180)

$ErrorActionPreference = 'Continue'
Set-Location (Join-Path $PSScriptRoot '..')

$Base   = 'http://127.0.0.1:8000'
$Jaeger = 'http://127.0.0.1:16686'
$Prom   = 'http://127.0.0.1:9090'
$ProductId   = 'p0000001-0000-0000-0000-000000000001'
$WarehouseId = 'w0000001-0000-0000-0000-000000000001'
$PathOk       = "/api/v1/catalog/products/${ProductId}?warehouse_id=${WarehouseId}"
$PathNoStock  = "/api/v1/catalog/products/${ProductId}?warehouse_id=non-existent-warehouse"
$PathNoProd   = '/api/v1/catalog/products/non-existent-product-id'
$TmpFile = Join-Path $env:TEMP 'obs-resp.json'
$script:Fail = 0

function Step($Text) {
    Write-Host ''
    Write-Host ('=' * 60) -ForegroundColor Cyan
    Write-Host ("[{0}] {1}" -f (Get-Date -Format 'HH:mm:ss'), $Text) -ForegroundColor Cyan
    Write-Host ('=' * 60) -ForegroundColor Cyan
}

function Set-InventoryMode([int]$DelayMs, [string]$SimError) {
    Write-Host ">> inventory-service: SIMULATE_DELAY_MS=$DelayMs SIMULATE_ERROR=$SimError"
    $env:SIMULATE_DELAY_MS = "$DelayMs"
    $env:SIMULATE_ERROR = $SimError
    docker compose up -d --no-deps --wait --wait-timeout 60 inventory-service 2>&1 | Out-Null
    if ($LASTEXITCODE -ne 0) { Write-Host '   GAGAL me-restart inventory-service' -ForegroundColor Red; $script:Fail++ }
}

function Invoke-Catalog([string]$Label, [string]$Path, [string]$Expect) {
    $r = curl.exe -s --max-time 8 -o $TmpFile -w '%{http_code} %{time_total}' "$Base$Path"
    $code, $time = "$r" -split ' '
    $body = ''
    if (Test-Path $TmpFile) { $body = ([string](Get-Content $TmpFile -Raw)) -replace "`r?`n", ''; Remove-Item $TmpFile }
    if (-not $body) { $body = '(body kosong)' }
    if ($body.Length -gt 110) { $body = $body.Substring(0, 110) + '...' }
    $ok = ($code -eq $Expect)
    $color = if ($ok) { 'Green' } else { 'Red' }
    Write-Host ("  {0,-20} -> HTTP {1} ({2}s) {3}" -f $Label, $code, $time, $body) -ForegroundColor $color
    if (-not $ok) { Write-Host "     diharapkan HTTP $Expect" -ForegroundColor Red; $script:Fail++ }
}

function Send-Traffic([string]$Name, [int]$Seconds, [string]$Mode) {
    Write-Host ">> Fase $Name selama $Seconds detik..."
    $sw = [Diagnostics.Stopwatch]::StartNew()
    $n = 0
    while ($sw.Elapsed.TotalSeconds -lt $Seconds) {
        $n++
        $path = $PathOk
        if ($Mode -eq 'normal' -and ($n % 10 -eq 0)) { $path = $PathNoStock }
        curl.exe -s --max-time 6 -o NUL "$Base$path" | Out-Null
        switch ($Mode) { 'normal' { Start-Sleep -Milliseconds 250 } 'slow' { Start-Sleep -Milliseconds 200 } default { Start-Sleep -Milliseconds 300 } }
    }
    Write-Host "   Selesai fase $Name ($n request)."
}

function Get-Traces([string]$Query) {
    try { return @((Invoke-RestMethod "$Jaeger/api/traces?$Query" -TimeoutSec 10).data) } catch { return @() }
}

function Get-TraceInfo($Tr) {
    $svc = @{}
    foreach ($p in $Tr.processes.PSObject.Properties) { $svc[$p.Name] = $p.Value.serviceName }
    $start = ($Tr.spans | Measure-Object -Property startTime -Minimum).Minimum
    $end = ($Tr.spans | ForEach-Object { $_.startTime + $_.duration } | Measure-Object -Maximum).Maximum
    $isErr = @($Tr.spans | Where-Object {
        @($_.tags | Where-Object { ($_.key -eq 'error' -and "$($_.value)" -eq 'True') -or ($_.key -eq 'otel.status_code' -and $_.value -eq 'ERROR') }).Count -gt 0
    }).Count -gt 0
    $isSlow = @($Tr.spans | Where-Object { $_.operationName -eq 'inventory.simulate_delay' }).Count -gt 0
    [pscustomobject]@{
        Id = $Tr.traceID; Start = $start; Total = [math]::Max($end - $start, 1)
        Trace = $Tr; Svc = $svc; Services = @($svc.Values | Sort-Object -Unique)
        IsErr = $isErr; IsSlow = $isSlow
    }
}

function Test-TwoServices($Info) {
    ($Info.Services -contains 'catalog-service') -and ($Info.Services -contains 'inventory-service')
}

function Show-Trace([string]$Label, $Info) {
    Write-Host ''
    Write-Host ("[{0}] trace_id={1} | total={2:N2} ms | spans={3} | services={4}" -f $Label, $Info.Id, ($Info.Total / 1000), $Info.Trace.spans.Count, ($Info.Services -join ', ')) -ForegroundColor Yellow
    Write-Host "  Buka: $Jaeger/trace/$($Info.Id)"
    $Info.Trace.spans | Sort-Object duration -Descending | Select-Object -First 7 | ForEach-Object {
        $pct = $_.duration / $Info.Total * 100
        Write-Host ("  - {0,-18} | {1,-52} | {2,9:N2} ms ({3,6:N2}%)" -f $Info.Svc[$_.processID], $_.operationName, ($_.duration / 1000), $pct)
    }
}

# ---------------------------------------------------------------- 0
Step '0. Status stack'
docker compose ps --format 'table {{.Service}}\t{{.Status}}'

# Pemanasan: request pertama setelah stack (re)start bisa >3 s karena koneksi gRPC dan MySQL
# baru dibuka, sehingga KrakenD membalas 500. Ulangi sampai 200 agar tidak dihitung sebagai gagal.
Write-Host '>> Pemanasan koneksi catalog -> inventory...'
$warm = $false
foreach ($i in 1..10) {
    $code = curl.exe -s --max-time 8 -o NUL -w '%{http_code}' "$Base$PathOk"
    Write-Host "   percobaan $i -> HTTP $code"
    if ($code -eq '200') { $warm = $true; break }
    Start-Sleep -Seconds 2
}
if (-not $warm) { Write-Host '   PERINGATAN: layanan belum merespons 200 setelah 10 percobaan' -ForegroundColor Yellow }

# ---------------------------------------------------------------- 1
Step '1. Skenario NORMAL (catalog-service -> inventory-service via gRPC)'
Set-InventoryMode 0 'false'
1..5 | ForEach-Object { Invoke-Catalog "normal-$_" $PathOk '200' }

# ---------------------------------------------------------------- 2
Step '2. Skenario LAMBAT (SIMULATE_DELAY_MS=1000 di inventory-service)'
Set-InventoryMode 1000 'false'
1..3 | ForEach-Object { Invoke-Catalog "slow-$_" $PathOk '200' }

# ---------------------------------------------------------------- 3
Step '3. Skenario GALAT (404 tidak ditemukan dan 5xx SIMULATE_ERROR=true)'
Set-InventoryMode 0 'false'
Invoke-Catalog 'error-404-product' $PathNoProd '404'
Invoke-Catalog 'error-404-stock' $PathNoStock '404'
Set-InventoryMode 0 'true'
1..3 | ForEach-Object { Invoke-Catalog "error-5xx-$_" $PathOk '502' }

# ---------------------------------------------------------------- 4
Step "4. Trafik simulasi $TrafficSeconds detik untuk panel Grafana [5m]"
$a = [math]::Max([int]($TrafficSeconds * 0.5), 15)
$b = [math]::Max([int]($TrafficSeconds * 0.25), 15)
$c = [math]::Max($TrafficSeconds - $a - $b, 15)
Set-InventoryMode 0 'false';    Send-Traffic 'A-Normal' $a 'normal'
Set-InventoryMode 1000 'false'; Send-Traffic 'B-Lambat-1000ms' $b 'slow'
Set-InventoryMode 0 'true';     Send-Traffic 'C-Galat-5xx' $c 'error'
Set-InventoryMode 0 'false'
Invoke-Catalog 'post-check-normal' $PathOk '200'
Write-Host '>> Menunggu 16 detik untuk satu siklus scrape Prometheus...'
Start-Sleep -Seconds 16

# ---------------------------------------------------------------- 5
Step '5. Trace di Jaeger (normal, lambat, galat) dan persentase bottleneck'
$recent = @(Get-Traces 'service=catalog-service&limit=200' | ForEach-Object { Get-TraceInfo $_ } | Where-Object { Test-TwoServices $_ })
$slow   = @(Get-Traces 'service=catalog-service&minDuration=900ms&limit=10' | ForEach-Object { Get-TraceInfo $_ } | Where-Object { Test-TwoServices $_ })
$errs   = @(Get-Traces 'service=catalog-service&tags=%7B%22error%22%3A%22true%22%7D&limit=50' | ForEach-Object { Get-TraceInfo $_ } | Where-Object { Test-TwoServices $_ })
Write-Host "Trace lintas 2 layanan: recent=$($recent.Count), lambat=$($slow.Count), galat=$($errs.Count)"

$normal = $recent | Where-Object { -not $_.IsErr -and -not $_.IsSlow } | Sort-Object Start -Descending | Select-Object -First 1
if ($normal) { Show-Trace 'NORMAL' $normal } else { Write-Host 'GAGAL: trace normal tidak ditemukan' -ForegroundColor Red; $script:Fail++ }
if ($slow.Count -gt 0) { Show-Trace 'LAMBAT' $slow[0] } else { Write-Host 'GAGAL: trace lambat tidak ditemukan' -ForegroundColor Red; $script:Fail++ }
if ($errs.Count -gt 0) { Show-Trace 'GALAT' $errs[0] } else { Write-Host 'GAGAL: trace galat tidak ditemukan' -ForegroundColor Red; $script:Fail++ }

# ---------------------------------------------------------------- 6
if ($normal) {
    Step "6. Korelasi log JSON lintas layanan (trace_id=$($normal.Id))"
    foreach ($s in 'catalog-service', 'inventory-service') {
        Write-Host "--- $s ---"
        $hits = @(docker compose logs --no-log-prefix $s 2>&1 | Select-String -SimpleMatch $normal.Id)
        if ($hits.Count -gt 0) { $hits | ForEach-Object { Write-Host $_.Line } }
        else { Write-Host "GAGAL: trace_id tidak ada di log $s" -ForegroundColor Red; $script:Fail++ }
    }
}

# ---------------------------------------------------------------- 7
Step '7. Prometheus targets dan kueri RED'
try {
    $targets = (Invoke-RestMethod "$Prom/api/v1/targets" -TimeoutSec 10).data.activeTargets
    foreach ($t in $targets) {
        $color = if ($t.health -eq 'up') { 'Green' } else { 'Red' }
        Write-Host ("  {0,-20} {1,-36} {2}" -f $t.labels.job, $t.scrapeUrl, $t.health.ToUpper()) -ForegroundColor $color
        if ($t.health -ne 'up') { $script:Fail++ }
    }
} catch { Write-Host 'GAGAL: Prometheus tidak bisa diakses' -ForegroundColor Red; $script:Fail++ }

$queries = [ordered]@{
    'Rate (RPS)'     = 'sum by (service) (rate(http_requests_total[5m]))'
    'Error 5xx (%)'  = 'sum(rate(http_requests_total{status=~"5.."}[5m])) / sum(rate(http_requests_total[5m])) * 100'
    'p95 (detik)'    = 'histogram_quantile(0.95, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))'
    'p99 (detik)'    = 'histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))'
}
foreach ($k in $queries.Keys) {
    try {
        $res = (Invoke-RestMethod "$Prom/api/v1/query" -Body @{ query = $queries[$k] } -TimeoutSec 10).data.result
        foreach ($row in $res) {
            $lbl = if ($row.metric.service) { $row.metric.service } else { 'total' }
            Write-Host ("  {0,-14} {1,-18} {2:N3}" -f $k, $lbl, [double]$row.value[1])
        }
    } catch { Write-Host "  $k : kueri gagal" -ForegroundColor Red }
}

# ---------------------------------------------------------------- selesai
Step 'Ringkasan'
Write-Host 'Jaeger UI  : http://localhost:16686'
Write-Host 'Prometheus : http://localhost:9090/targets'
Write-Host 'Grafana    : http://localhost:3000/d/supermart-observability  (admin / admin)'
if ($script:Fail -eq 0) { Write-Host 'SEMUA PEMERIKSAAN LULUS' -ForegroundColor Green }
else { Write-Host "$($script:Fail) pemeriksaan GAGAL" -ForegroundColor Red }
Remove-Item Env:SIMULATE_DELAY_MS, Env:SIMULATE_ERROR -ErrorAction SilentlyContinue
