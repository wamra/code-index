# Install or upgrade code-index on Windows (PowerShell), from a release archive or a checkout.
# The script only obtains the binary (code-index.exe next to it in a release archive, -Binary FILE,
# or a build with Go) and swaps it into -BinDir ($env:LOCALAPPDATA\code-index\bin by default).
# Everything else is decided by `code-index setup`, the same command install.sh runs, so a re-run
# converges instead of installing things twice: one plugin copy, one code-search skill, one trigger
# for the automatic runs, no config file unless -WriteConfig. A second run right after the first
# prints "setup: no changes".
# Nothing under ~\.claude (the plugin, the skill, the trigger in settings.json) is touched
# unless you agree: pass -Yes, or answer the prompt in an interactive console. Without either,
# only the binary is installed and the ~\.claude steps are skipped. -DryRun never asks.
# UNTESTED on Windows: written and parse-checked on macOS only.
#
# Usage: install.ps1 [-Binary FILE] [-BinDir DIR] [-Yes] [-NoSkill] [-NoMod] [-WriteConfig] [-DryRun]
param(
  [string]$Binary = '',
  [string]$BinDir = (Join-Path $env:LOCALAPPDATA 'code-index\bin'),
  [switch]$Yes, [switch]$NoSkill, [switch]$NoMod, [switch]$WriteConfig, [switch]$DryRun
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$target = Join-Path $BinDir 'code-index.exe'

# Archive layout: the script and the binary share a directory.
if (-not $Binary) {
  $next = Join-Path $PSScriptRoot 'code-index.exe'
  if (Test-Path -LiteralPath $next) { $Binary = $next }
}
$tmp = $null
try {
  if ($Binary) {
    if (-not (Test-Path -LiteralPath $Binary -PathType Leaf)) { throw "binary not found: $Binary" }
    $src = $Binary
  } else {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) { throw 'Go is required to build from source (or use a release archive): https://go.dev/dl/' }
    $tmp = Join-Path ([System.IO.Path]::GetTempPath()) ('code-index-' + [System.Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    $src = Join-Path $tmp 'code-index.exe'
    $version = 'dev'
    $described = git -C $root describe --tags --always --dirty 2>$null
    if ($LASTEXITCODE -eq 0 -and $described) { $version = $described }
    Write-Host '== building code-index'
    $env:CGO_ENABLED = '0'
    Push-Location $root
    try { go build -ldflags "-s -w -X main.version=$version" -o $src ./cmd/code-index } finally { Pop-Location }
    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
  }

  # What is installed now: its version, and whether it is byte-identical to the new binary.
  $oldVersion = ''
  $identical = $false
  if (Test-Path -LiteralPath $target -PathType Leaf) {
    try {
      $line = (& $target version 2>$null | Select-Object -First 1)
      if ($LASTEXITCODE -eq 0 -and $line) { $oldVersion = ($line -split '\s+')[1] }
    } catch { $oldVersion = '' }
    if ((Get-FileHash -LiteralPath $src -Algorithm SHA256).Hash -eq (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash) { $identical = $true }
  }

  $runner = $src
  if (-not $DryRun) {
    New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
    if (-not $identical) {
      # a running code-index.exe cannot be overwritten but can be renamed away
      Copy-Item -LiteralPath $src -Destination "$target.new" -Force
      if (Test-Path -LiteralPath $target) { Move-Item -LiteralPath $target -Destination "$target.old" -Force }
      Move-Item -LiteralPath "$target.new" -Destination $target -Force
      Remove-Item -LiteralPath "$target.old" -Force -ErrorAction SilentlyContinue
    }
    $runner = $target
  }

  $setupArgs = @('setup', '--binary', $target, "--previous-version=$oldVersion")
  if ($identical) { $setupArgs += '--previous-identical' }
  if ($NoSkill) { $setupArgs += '--no-skill' }
  if ($NoMod) { $setupArgs += '--no-mod' }
  if ($WriteConfig) { $setupArgs += '--write-config' }
  if ($DryRun) { $setupArgs += '--dry-run' }
  if (-not $DryRun -and -not $Yes -and -not ($NoSkill -and $NoMod)) {
    $ok = $false
    if ([Environment]::UserInteractive -and -not [Console]::IsInputRedirected) {
      $ok = ((Read-Host 'Let setup change ~\.claude (the code-index-search plugin, the code-search skill, the automatic-index trigger)? [y/N]') -match '^(y|yes)$')
    }
    if (-not $ok) {
      Write-Host 'skipped: the ~\.claude steps (not confirmed; pass -Yes to do them, or run code-index setup later)'
      $setupArgs += '--no-skill', '--no-mod'
    }
  }
  Write-Host '== setup'
  & $runner @setupArgs
  $rc = $LASTEXITCODE

  if (-not $DryRun) {
    Write-Host '== health check (configuration, language servers, embedder, duplicates)'
    & $target doctor --no-index
    Write-Host 'Next: cd <repo>; code-index index    (embeddings: code-index index --embed)'
  }
  exit $rc
} finally {
  if ($tmp) {
    Remove-Item -LiteralPath (Join-Path $tmp 'code-index.exe') -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
  }
}
