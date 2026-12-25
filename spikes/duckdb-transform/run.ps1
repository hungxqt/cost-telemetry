# Runs the DuckDB transformation spike in Docker and writes one JSON result per
# dataset and mode into results/. Data lives in a named volume because bind
# mounts are not available on every developer machine.
#
#   ./run.ps1 -Build -Generate                  # first run
#   ./run.ps1 -Datasets cur-daily -Modes duckdb # one combination
param(
  [string[]]$Datasets = @('cur-daily', 'cur-hourly', 'flow'),
  [string[]]$Modes = @('duckdb', 'postgres'),
  [switch]$Build,
  [switch]$Generate,
  [string]$Image = 'ct-spike-duckdb:local',
  [string]$PostgresImage = 'pgvector/pgvector:pg18',
  [string]$BenchCpus = '2',
  [string]$BenchMemory = '4g',
  [string]$DbCpus = '2',
  [string]$DbMemory = '8g'
)
$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$volume = 'ct-spike-data'
$network = 'ct-spike'
$pg = 'ct-spike-pg'
$results = Join-Path $here 'results'
New-Item -ItemType Directory -Force $results | Out-Null

$script:Secrets = @()
function Invoke-Docker([string[]]$Arguments) {
  $out = & docker @Arguments
  if ($LASTEXITCODE -ne 0) {
    $cmd = "docker $($Arguments -join ' ')"
    foreach ($s in $script:Secrets) { $cmd = $cmd.Replace($s, '***') }
    throw "$cmd failed ($LASTEXITCODE)"
  }
  return $out
}

$generators = @{
  'cur-daily'  = @('cur', '-out', '/data/cur-daily', '-accounts', '50', '-resources', '400', '-granularity', 'daily')
  'cur-hourly' = @('cur', '-out', '/data/cur-hourly', '-accounts', '50', '-resources', '200', '-granularity', 'hourly')
  'flow'       = @('flow', '-out', '/data/flow', '-accounts', '50', '-interfaces', '100', '-records', '20000000')
}

if ($Build) {
  $t = [Diagnostics.Stopwatch]::StartNew()
  Invoke-Docker @('build', '-t', $Image, $here) | Out-Null
  Write-Output ("build: {0:N0} s" -f $t.Elapsed.TotalSeconds)
}

& docker network inspect $network *> $null
if ($LASTEXITCODE -ne 0) { Invoke-Docker @('network', 'create', $network) | Out-Null }
Invoke-Docker @('volume', 'create', $volume) | Out-Null

if ($Generate) {
  foreach ($d in $Datasets) {
    $gen = Invoke-Docker (@('run', '--rm', '-v', "${volume}:/data", $Image, '/usr/local/bin/gen') + $generators[$d])
    Write-Output "generated: $gen"
    $gen | Set-Content -Encoding ASCII (Join-Path $results "dataset-$d.json")
  }
}

function Read-Cgroup([string]$file) {
  return (Invoke-Docker @('exec', $pg, 'cat', "/sys/fs/cgroup/$file"))
}

foreach ($d in $Datasets) {
  $workload = if ($d -like 'cur*') { 'cur' } else { 'flow' }
  foreach ($m in $Modes) {
    & docker rm -f -v $pg *> $null
    $bytes = New-Object byte[] 24
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    $password = [Convert]::ToBase64String($bytes) -replace '[+/=]', 'x'
    $script:Secrets += $password
    Invoke-Docker @('run', '-d', '--name', $pg, '--network', $network, '--cpus', $DbCpus, '--memory', $DbMemory,
      '--shm-size', '1g', '-e', "POSTGRES_PASSWORD=$password", '-e', 'POSTGRES_DB=spike', $PostgresImage,
      '-c', 'shared_buffers=2GB', '-c', 'work_mem=64MB', '-c', 'maintenance_work_mem=512MB',
      '-c', 'max_wal_size=8GB', '-c', 'synchronous_commit=off', '-c', 'max_parallel_workers_per_gather=2') | Out-Null
    $ready = $false
    for ($i = 0; $i -lt 60; $i++) {
      & docker exec $pg pg_isready -U postgres -d spike *> $null
      if ($LASTEXITCODE -eq 0) { $ready = $true; break }
      Start-Sleep -Seconds 1
    }
    if (-not $ready) { throw 'PostgreSQL did not become ready' }
    Start-Sleep -Seconds 2
    $cpuBefore = [int64](((Read-Cgroup 'cpu.stat') | Where-Object { $_ -like 'usage_usec*' }) -split ' ')[1]

    $dsn = "postgres://postgres:${password}@${pg}:5432/spike?sslmode=disable"
    $runId = "$d-$m"
    $line = Invoke-Docker @('run', '--rm', '--network', $network, '--cpus', $BenchCpus, '--memory', $BenchMemory,
      '-v', "${volume}:/data", '-e', "CT_SPIKE_PG=$dsn", $Image, '/usr/local/bin/bench',
      '-mode', $m, '-workload', $workload, '-input', "/data/$d", '-lake', "/data/lake/$runId", '-run-id', $runId)

    $cpuAfter = [int64](((Read-Cgroup 'cpu.stat') | Where-Object { $_ -like 'usage_usec*' }) -split ' ')[1]
    $peak = [int64](Read-Cgroup 'memory.peak')
    $r = ($line | Select-Object -Last 1) | ConvertFrom-Json
    $r | Add-Member -NotePropertyName 'postgres' -NotePropertyValue ([ordered]@{
        cpu_millis = [int64](($cpuAfter - $cpuBefore) / 1000)
        cgroup_memory_peak_bytes = $peak
        cpus = $DbCpus; memory = $DbMemory
      })
    $r | Add-Member -NotePropertyName 'bench_limits' -NotePropertyValue ([ordered]@{ cpus = $BenchCpus; memory = $BenchMemory })
    $json = $r | ConvertTo-Json -Depth 6
    $json | Set-Content -Encoding ASCII (Join-Path $results "$runId.json")
    Write-Output ("{0}: {1:N1} s, mart rows {2}, md5 {3}" -f $runId, $r.total_seconds, $r.mart.rows, $r.mart.md5)
    # -v also removes the anonymous data volume of the PostgreSQL image.
    & docker rm -f -v $pg *> $null
    & docker run --rm -v "${volume}:/data" $Image /usr/local/bin/gen clean "/data/lake/$runId" *> $null
  }
}
