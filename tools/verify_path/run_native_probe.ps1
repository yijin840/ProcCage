$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$log = Join-Path $root ('native-probe-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
Start-Transcript -Path $log -Force | Out-Null
try {
    Set-Location -LiteralPath (Split-Path (Split-Path $root -Parent) -Parent)
    & (Join-Path $root 'native_probe.exe')
    $result = $LASTEXITCODE
} catch { Write-Host "ERROR: $_"; $result = 1 } finally { Stop-Transcript | Out-Null }
exit $result
