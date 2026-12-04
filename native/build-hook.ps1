<#
.SYNOPSIS
    Builds hook64.dll for ProcCage.

.DESCRIPTION
    Compiles the user-mode hook and MinHook from source. The resulting DLL must
    sit next to ProcCage.exe in a bin directory, because the launcher resolves
    bin\hook64.dll relative to the executable.

    Requires a 64-bit MinGW-w64 gcc on PATH, or pass -CC explicitly.

.PARAMETER CC
    Path to gcc. Defaults to "gcc" on PATH.

.PARAMETER OutDir
    Output directory. Defaults to build\bin\bin, which is where wails build
    places the executable and what the release archive expects.

.EXAMPLE
    .\native\build-hook.ps1

.EXAMPLE
    .\native\build-hook.ps1 -CC C:\msys64\mingw64\bin\gcc.exe
#>
param(
    [string]$CC = "gcc",
    [string]$OutDir = "build/bin/bin"
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)

$hook = Join-Path $root 'native/hook/proccage_hook.c'
$minhook = Join-Path $root 'native/minhook'

if (-not (Test-Path $hook)) { throw "hook source not found: $hook" }
if (-not (Test-Path (Join-Path $minhook 'src/hook.c'))) { throw "minhook source not found: $minhook" }

$sources = @(
    $hook
    (Join-Path $minhook 'src/buffer.c')
    (Join-Path $minhook 'src/hook.c')
    (Join-Path $minhook 'src/trampoline.c')
    (Join-Path $minhook 'src/hde/hde64.c')
)

New-Item -ItemType Directory -Force -Path (Join-Path $root $OutDir) | Out-Null
$target = Join-Path $root (Join-Path $OutDir 'hook64.dll')

$flags = @(
    '-O2', '-shared', '-static-libgcc', '-Wall', '-Wno-unused-parameter'
    '-I' + (Join-Path $minhook 'include')
    '-I' + (Join-Path $minhook 'src')
    '-I' + (Join-Path $minhook 'src/hde')
    '-o', $target
) + $sources + @('-lws2_32', '-ldnsapi')

Write-Host "Building hook64.dll with: $CC"
# gcc writes warnings to stderr; PowerShell would treat that as a terminating
# error under 'Stop', so the exit code is the source of truth here.
$prevEAP = $ErrorActionPreference
$ErrorActionPreference = 'Continue'
& $CC @flags 2>&1 | ForEach-Object { Write-Host $_ }
$code = $LASTEXITCODE
$ErrorActionPreference = $prevEAP
if ($code -ne 0) { throw "gcc failed with exit code $code" }

$info = Get-Item $target
Write-Host ("Built {0} ({1:N0} bytes)" -f $info.FullName, $info.Length)
