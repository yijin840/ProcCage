param(
    [string]$WinDivertBinDir = "",
    [string]$Version = "",
    [switch]$SkipWailsBuild
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

if (-not $WinDivertBinDir) {
    $candidates = @(
        "C:\WinDivert-2.2.2-A\x64",
        "D:\ProxyBridge"
    )
    $existingRel = Get-ChildItem (Join-Path $repoRoot 'build\release') -Directory -ErrorAction SilentlyContinue |
        Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if ($existingRel) {
        $candidates += (Join-Path $existingRel.FullName 'bin')
    }
    foreach ($c in $candidates) {
        if ((Test-Path (Join-Path $c 'WinDivert.dll')) -and (Test-Path (Join-Path $c 'WinDivert64.sys'))) {
            $WinDivertBinDir = $c
            break
        }
    }
}
if (-not $WinDivertBinDir) {
    throw "WinDivert 2.2.2 binaries (WinDivert.dll + WinDivert64.sys) not found. Pass -WinDivertBinDir <path>."
}

$dirName = if ($Version) { "ProcCage-$Version-windows-amd64" } else { "ProcCage-windows-amd64" }
$relRoot = Join-Path $repoRoot 'build\release'
$relDir = Join-Path $relRoot $dirName
$binOut = Join-Path $relDir 'bin'
$licOut = Join-Path $relDir 'licenses'

# Preserve WinDivert copies in temp if the only source was inside build\release
$tempWD = Join-Path ([System.IO.Path]::GetTempPath()) ("proccage-wd-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force $tempWD | Out-Null
try {
    Copy-Item -Force (Join-Path $WinDivertBinDir 'WinDivert.dll') (Join-Path $tempWD 'WinDivert.dll')
    Copy-Item -Force (Join-Path $WinDivertBinDir 'WinDivert64.sys') (Join-Path $tempWD 'WinDivert64.sys')

    if (Test-Path $relDir) { Remove-Item -Recurse -Force $relDir }
    New-Item -ItemType Directory -Force $binOut, $licOut | Out-Null

    Write-Host "[1/5] Building customized ProxyBridgeCore.dll..." -ForegroundColor Cyan
    & (Join-Path $repoRoot 'native\proxybridge\build.ps1') -OutDir $binOut -WinDivertBinDir $tempWD

    Write-Host "[2/5] Building ProcCageHelper.exe..." -ForegroundColor Cyan
    go build -trimpath -ldflags="-H=windowsgui -s -w" -o (Join-Path $binOut 'ProcCageHelper.exe') ./cmd/proccage-helper
    if ($LASTEXITCODE -ne 0) { throw "go build ProcCageHelper.exe failed" }

    if (-not $SkipWailsBuild) {
        Write-Host "[3/5] Building ProcCage.exe with Wails..." -ForegroundColor Cyan
        $wailsCmd = Get-Command wails -ErrorAction SilentlyContinue
        if (-not $wailsCmd) {
            $goBinWails = Join-Path (go env GOPATH) 'bin\wails.exe'
            if (Test-Path $goBinWails) { $wailsCmd = $goBinWails } else { throw "wails CLI not found on PATH or GOPATH\bin" }
        } else {
            $wailsCmd = $wailsCmd.Source
        }
        & $wailsCmd build -trimpath -o ProcCage.exe -nosyncgomod
        if ($LASTEXITCODE -ne 0) { throw "wails build failed" }
        Move-Item -Force (Join-Path $repoRoot 'build\bin\ProcCage.exe') (Join-Path $relDir 'ProcCage.exe')
        Remove-Item -Recurse -Force (Join-Path $repoRoot 'build\bin') -ErrorAction SilentlyContinue
    }

    Write-Host "[4/5] Staging licenses and documentation..." -ForegroundColor Cyan
    Copy-Item -Force (Join-Path $repoRoot 'LICENSE') (Join-Path $licOut 'LICENSE-ProcCage-Apache-2.0.txt')
    Copy-Item -Force (Join-Path $repoRoot 'native\proxybridge\licenses\LICENSE-ProxyBridge.txt') (Join-Path $licOut 'LICENSE-ProxyBridge-MIT.txt')
    Copy-Item -Force (Join-Path $repoRoot 'native\proxybridge\licenses\LICENSE-WinDivert.txt') (Join-Path $licOut 'LICENSE-WinDivert-LGPLv3.txt')
    Copy-Item -Force (Join-Path $repoRoot 'README.md') (Join-Path $relDir 'README.md')
    Copy-Item -Force (Join-Path $repoRoot 'LICENSE') (Join-Path $relDir 'LICENSE')

    $gitRev = (git rev-parse --short HEAD 2>$null)
    Copy-Item -Force (Join-Path $repoRoot 'CHANGELOG.md') $relDir
    $verLabel = if ($Version) { "$Version ($gitRev)" } elseif ($gitRev) { $gitRev } else { "dev" }
    "ProcCage $verLabel ($(Get-Date -Format 'yyyy-MM-dd HH:mm:ss'))" | Set-Content -Encoding utf8 (Join-Path $relDir 'VERSION.txt')

    Write-Host "[5/5] Creating release archive..." -ForegroundColor Cyan
    $zipName = if ($Version) { "ProcCage-$Version-windows-amd64.zip" } else { "ProcCage-windows-amd64.zip" }
    $zipPath = Join-Path $relRoot $zipName
    if (Test-Path $zipPath) { Remove-Item -Force $zipPath }
    Compress-Archive -Path "$relDir\*" -DestinationPath $zipPath -CompressionLevel Optimal

    $shaPath = Join-Path $relRoot 'SHA256SUMS.txt'
    $zipHash = (Get-FileHash -Algorithm SHA256 $zipPath).Hash.ToLowerInvariant()
    "$zipHash  $zipName" | Set-Content -Encoding ascii $shaPath

    Write-Host "Release ready: $relDir" -ForegroundColor Green
    Write-Host "Archive ready: $zipPath ($zipHash)" -ForegroundColor Green
    Get-ChildItem -Recurse -File $relDir | Select-Object @{n='File';e={$_.FullName.Substring($relDir.Length+1)}}, Length | Format-Table -AutoSize
} finally {
    Remove-Item -Recurse -Force $tempWD -ErrorAction SilentlyContinue
}
