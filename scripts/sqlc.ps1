# Run sqlc in a container without bind mounts (works even when Docker Desktop
# does not share the repository folder). Usage: scripts/sqlc.ps1 [generate|diff|vet]
# "generate" copies the generated package back to internal/db/dbgen.
param(
  [ValidateSet('generate', 'diff', 'vet')]
  [string]$Command = 'generate'
)
$ErrorActionPreference = 'Stop'
$image = 'sqlc/sqlc:1.32.0'
$root = (& git rev-parse --show-toplevel).Trim()

$stage = Join-Path ([System.IO.Path]::GetTempPath()) ('ct-sqlc-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Force (Join-Path $stage 'internal/db') | Out-Null
try {
  Copy-Item (Join-Path $root 'sqlc.yaml') $stage
  foreach ($dir in 'migrations', 'queries', 'dbgen') {
    $src = Join-Path $root "internal/db/$dir"
    if (Test-Path $src) { Copy-Item $src (Join-Path $stage "internal/db/$dir") -Recurse }
  }
  $id = (& docker create -w /src $image $Command).Trim()
  try {
    & docker cp "$stage/." "${id}:/src" | Out-Null
    & docker start -a $id
    if ($LASTEXITCODE -ne 0) { throw "sqlc $Command failed" }
    if ($Command -eq 'generate') {
      $out = Join-Path $root 'internal/db/dbgen'
      if (Test-Path $out) { Remove-Item $out -Recurse -Force }
      & docker cp "${id}:/src/internal/db/dbgen" $out | Out-Null
      Write-Output "sqlc: generated $out"
    }
  } finally {
    & docker rm -f $id | Out-Null
  }
} finally {
  Remove-Item $stage -Recurse -Force -ErrorAction SilentlyContinue
}
