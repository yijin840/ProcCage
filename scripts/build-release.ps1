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
        "D:\ProxyBridge",
        (Join-Path $repoRoot "build\bin\bin"),
        (Join-Path $repoRoot "native\proxybridge\out")
    )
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

$binOut = Join-Path $repoRoot 'build\bin\bin'
$licOut = Join-Path $repoRoot 'build\bin\licenses'
New-Item -ItemType Directory -Force $binOut, $licOut | Out-Null

Write-Host "[1/5] Building customized ProxyBridgeCore.dll..." -ForegroundColor Cyan
& (Join-Path $repoRoot 'native\proxybridge\build.ps1') -OutDir $binOut -WinDivertBinDir $WinDivertBinDir

Write-Host "[2/5] Building ProcCageHelper.exe..." -ForegroundColor Cyan
go build -ldflags="-H=windowsgui -s -w" -o (Join-Path $binOut 'ProcCageHelper.exe') ./cmd/proccage-helper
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
    & $wailsCmd build -o ProcCage.exe -nosyncgomod
    if ($LASTEXITCODE -ne 0) { throw "wails build failed" }
}

Write-Host "[4/5] Staging clean release directory..." -ForegroundColor Cyan
Copy-Item -Force (Join-Path $repoRoot 'LICENSE') (Join-Path $licOut 'LICENSE-ProcCage-Apache-2.0.txt')
Copy-Item -Force (Join-Path $repoRoot 'native\proxybridge\licenses\LICENSE-ProxyBridge.txt') (Join-Path $licOut 'LICENSE-ProxyBridge-MIT.txt')
Copy-Item -Force (Join-Path $repoRoot 'native\proxybridge\licenses\LICENSE-WinDivert.txt') (Join-Path $licOut 'LICENSE-WinDivert-LGPLv3.txt')

$dirName = if ($Version) { "ProcCage-$Version-windows-amd64" } else { "ProcCage-windows-amd64" }
$relDir = Join-Path $repoRoot "build\release\$dirName"
if (Test-Path $relDir) { Remove-Item -Recurse -Force $relDir }
New-Item -ItemType Directory -Force (Join-Path $relDir 'bin'), (Join-Path $relDir 'licenses') | Out-Null

Copy-Item -Force (Join-Path $repoRoot 'build\bin\ProcCage.exe') (Join-Path $relDir 'ProcCage.exe')
foreach ($f in @('ProcCageHelper.exe', 'ProxyBridgeCore.dll', 'WinDivert.dll', 'WinDivert64.sys')) {
    Copy-Item -Force (Join-Path $binOut $f) (Join-Path $relDir "bin\$f")
}
Copy-Item -Force (Join-Path $licOut '*') (Join-Path $relDir 'licenses\')
Copy-Item -Force (Join-Path $repoRoot 'README.md') (Join-Path $relDir 'README.md')
Copy-Item -Force (Join-Path $repoRoot 'LICENSE') (Join-Path $relDir 'LICENSE')

$gitRev = (git rev-parse --short HEAD 2>$null)
$verLabel = if ($Version) { "$Version ($gitRev)" } elseif ($gitRev) { $gitRev } else { "dev" }
"ProcCage $verLabel ($(Get-Date -Format 'yyyy-MM-dd HH:mm:ss'))" | Set-Content -Encoding utf8 (Join-Path $relDir 'VERSION.txt')

Write-Host "[5/5] Creating release archive..." -ForegroundColor Cyan
$zipName = if ($Version) { "ProcCage-$Version-windows-amd64.zip" } else { "ProcCage-windows-amd64.zip" }
$zipPath = Join-Path $repoRoot "build\release\$zipName"
if (Test-Path $zipPath) { Remove-Item -Force $zipPath }
Compress-Archive -Path "$relDir\*" -DestinationPath $zipPath -CompressionLevel Optimal

$shaPath = Join-Path $repoRoot "build\release\SHA256SUMS.txt"
$zipHash = (Get-FileHash -Algorithm SHA256 $zipPath).Hash.ToLowerInvariant()
"$zipHash  $zipName" | Set-Content -Encoding ascii $shaPath

Write-Host "Release ready: $relDir" -ForegroundColor Green
Write-Host "Archive ready: $zipPath ($zipHash)" -ForegroundColor Green
Get-ChildItem -Recurse -File $relDir | Select-Object @{n='File';e={$_.FullName.Substring($relDir.Length+1)}}, Length | Format-Table -AutoSize
