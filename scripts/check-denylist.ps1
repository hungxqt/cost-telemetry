# Windows version of check-denylist.sh: fail when a file or path in the
# repository contains a denylisted term.
#
# Denylist format: one term per line, case-insensitive, fixed strings.
#   term      matches anywhere, including inside identifiers
#   w:term    matches only as a whole word (for short terms)
# Blank lines and lines starting with # are ignored.
# Location: -Denylist, or $env:DENYLIST_FILE, default .denylist (git-ignored).
# Exit codes: 0 clean, 1 violations found, 2 configuration error.
param(
  [string]$Denylist = $(if ($env:DENYLIST_FILE) { $env:DENYLIST_FILE } else { '.denylist' })
)
$ErrorActionPreference = 'Stop'

$root = (& git rev-parse --show-toplevel).Trim()
Set-Location -LiteralPath $root

if (-not (Test-Path -LiteralPath $Denylist)) {
  [Console]::Error.WriteLine("denylist missing: $Denylist")
  exit 2
}
$all = @(Get-Content -LiteralPath $Denylist -Encoding UTF8 |
  ForEach-Object { $_.Trim() } |
  Where-Object { $_ -and -not $_.StartsWith('#') })
$substr = @($all | Where-Object { -not $_.StartsWith('w:') })
$words = @($all | Where-Object { $_.StartsWith('w:') } | ForEach-Object { $_.Substring(2) } | Where-Object { $_ })
if ($substr.Count -eq 0 -and $words.Count -eq 0) {
  [Console]::Error.WriteLine("denylist has no terms: $Denylist")
  exit 2
}

$utf8 = New-Object System.Text.UTF8Encoding($false) # no BOM: a BOM would corrupt the first term
$found = $false

function Invoke-Scan([string[]]$terms, [string[]]$extra) {
  if ($terms.Count -eq 0) { return $false }
  $tmp = [System.IO.Path]::GetTempFileName()
  try {
    [System.IO.File]::WriteAllLines($tmp, $terms, $utf8)
    $gitArgs = @('grep', '-n', '-i', '-I', '-F') + $extra + @('--untracked', '-f', $tmp, '--', '.', ':(exclude).denylist')
    $hits = & git @gitArgs
    $rc = $LASTEXITCODE
    if ($rc -eq 0) {
      # Write to the console directly: function output would become part of the return value.
      $hits | ForEach-Object { [Console]::Out.WriteLine($_) }
      return $true
    }
    if ($rc -ne 1) { [Console]::Error.WriteLine("git grep failed (exit $rc)"); exit 2 }
    return $false
  } finally {
    Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
  }
}

if (Invoke-Scan $substr @()) { $found = $true }
if (Invoke-Scan $words @('-w')) { $found = $true }

$paths = @(& git ls-files --cached --others --exclude-standard)
$badPaths = @($paths | Where-Object {
  $p = $_.ToLowerInvariant()
  $sub = @($substr | Where-Object { $p.Contains($_.ToLowerInvariant()) }).Count -gt 0
  $word = @($words | Where-Object { $p -match ('(?<![a-z0-9_])' + [regex]::Escape($_.ToLowerInvariant()) + '(?![a-z0-9_])') }).Count -gt 0
  $sub -or $word
})
if ($badPaths.Count -gt 0) {
  Write-Output 'Paths containing denylisted terms:'
  $badPaths | ForEach-Object { Write-Output $_ }
  $found = $true
}

if ($found) {
  [Console]::Error.WriteLine('denylist: violations found (see above)')
  exit 1
}
Write-Output 'denylist: clean'
exit 0
