# Run the tests that need CGO (DuckDB) on a Windows machine without a C
# compiler: the repository is copied into a golang container (no bind mount,
# so it works when Docker Desktop does not share the folder), and
# integration tests start PostgreSQL through the host's Docker socket.
#
#   scripts/test-cgo.ps1                         # transform, cost, pipeline, devdata
#   scripts/test-cgo.ps1 -Integration            # adds -tags=integration
#   scripts/test-cgo.ps1 -Packages ./internal/pipeline/... -Run TestMultiCloud
param(
  [string[]]$Packages = @('./internal/transform/...', './internal/cost/...', './internal/pipeline/...', './internal/devdata/...', './internal/provider/...'),
  [switch]$Integration,
  [string]$Run = ''
)
$ErrorActionPreference = 'Stop'
# powershell -File passes a comma-separated list as one string.
$Packages = @($Packages | ForEach-Object { $_ -split ',' } | Where-Object { $_ })
$image = 'golang:1.27.5-trixie'
$root = (& git rev-parse --show-toplevel).Trim()

$stage = Join-Path ([System.IO.Path]::GetTempPath()) ('ct-cgo-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Force $stage | Out-Null
try {
  foreach ($item in 'go.mod', 'go.sum', 'cmd', 'internal', 'api') {
    Copy-Item (Join-Path $root $item) (Join-Path $stage $item) -Recurse
  }
  $args = @('test', '-count=1', '-p', '1')
  if ($Integration) { $args += '-tags=integration' }
  if ($Run) { $args += @('-run', $Run) }
  $args += $Packages
  $id = (& docker create -w /src `
      -v ct-gomod:/go/pkg/mod -v ct-gocache:/root/.cache/go-build `
      -v //var/run/docker.sock:/var/run/docker.sock `
      -e CGO_ENABLED=1 -e TESTCONTAINERS_HOST_OVERRIDE=host.docker.internal `
      -e TESTCONTAINERS_RYUK_DISABLED=true `
      --add-host host.docker.internal:host-gateway `
      $image go @args).Trim()
  try {
    & docker cp "$stage/." "${id}:/src" | Out-Null
    # go writes progress to stderr; only the exit code decides.
    $ErrorActionPreference = 'Continue'
    & docker start -a $id 2>&1 | ForEach-Object { "$_" }
    $code = $LASTEXITCODE
    $ErrorActionPreference = 'Stop'
    if ($code -ne 0) { throw "go test failed ($code)" }
  } finally {
    & docker rm -f $id | Out-Null
  }
} finally {
  Remove-Item $stage -Recurse -Force -ErrorAction SilentlyContinue
}
