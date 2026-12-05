# Copies the standalone recovery scripts into the release directory.
#
# They live in scripts/ because build/bin is a build output directory: wails
# build clears it, and .gitignore excludes it. Keeping the only copy there meant
# the scripts were never version controlled and disappeared on every clean
# build. The source stays in scripts/ and this step places a copy next to the
# executable, which is where a user needs it when the UI cannot start.
#
# Usage:
#   .\scripts\stage-recovery.ps1
#   .\scripts\stage-recovery.ps1 -OutDir build/bin

param(
    [string]$OutDir = "build/bin"
)

$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$sources = @(
    (Join-Path $root 'scripts/recover-proccage.ps1'),
    (Join-Path $root 'scripts/recover-proccage.cmd')
)

$target = Join-Path $root $OutDir
if (-not (Test-Path $target)) {
    New-Item -ItemType Directory -Force -Path $target | Out-Null
}

foreach ($src in $sources) {
    if (-not (Test-Path $src)) { throw "recovery script not found: $src" }
    $dest = Join-Path $target (Split-Path $src -Leaf)
    Copy-Item -Path $src -Destination $dest -Force
    Write-Host "staged $(Split-Path $dest -Leaf) -> $OutDir"
}

Write-Host "recovery scripts staged in $OutDir"
