param(
    [string]$OutDir = "$PSScriptRoot\out",
    [string]$WinDivertBinDir = "D:\ProxyBridge"
)

$ErrorActionPreference = 'Stop'
$srcDir = Join-Path $PSScriptRoot 'src'
$incDir = Join-Path $PSScriptRoot 'include'

New-Item -ItemType Directory -Force $OutDir | Out-Null

$winDivertDll = Join-Path $WinDivertBinDir 'WinDivert.dll'
$winDivertSys = Join-Path $WinDivertBinDir 'WinDivert64.sys'
if (!(Test-Path $winDivertDll) -or !(Test-Path $winDivertSys)) {
    throw "WinDivert 2.2.2 binaries not found in $WinDivertBinDir"
}

$sources = @(
    'ProxyBridge.c', 'pb_util.c', 'pb_process.c', 'pb_rules.c',
    'pb_proxy.c', 'pb_dns.c', 'pb_socks5.c', 'pb_http.c',
    'pb_conntrack.c', 'pb_relay.c', 'pb_udp.c', 'pb_sockmap.c'
) | ForEach-Object { Join-Path $srcDir $_ }

$outDll = Join-Path $OutDir 'ProxyBridgeCore.dll'
Write-Host "Building $outDll with GCC..." -ForegroundColor Cyan

$gccArgs = @(
    '-shared', '-O2', '-s', '-Wall', '-Wno-unused-function',
    '-D_WIN32_WINNT=0x0601', '-DPROXYBRIDGE_EXPORTS',
    "-I$incDir"
) + $sources + @(
    "-L$WinDivertBinDir",
    '-lWinDivert', '-lws2_32', '-liphlpapi',
    '-o', $outDll
)

& gcc @gccArgs
if ($LASTEXITCODE -ne 0) {
    throw "GCC build failed with exit code $LASTEXITCODE"
}

Copy-Item -Force $winDivertDll (Join-Path $OutDir 'WinDivert.dll')
Copy-Item -Force $winDivertSys (Join-Path $OutDir 'WinDivert64.sys')
Write-Host "Build succeeded: $outDll" -ForegroundColor Green
