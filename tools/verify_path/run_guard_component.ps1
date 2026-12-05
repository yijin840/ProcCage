$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$log = Join-Path $root ('guard-component-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
Start-Transcript -Path $log -Force | Out-Null
$installed = $false
$result = 1
try {
    $target = Join-Path $root 'test_protection.exe'
    & $target tcp4 '1.1.1.1:80'
    if ($LASTEXITCODE -ne 0) { throw 'Baseline direct connection unavailable.' }
    & (Join-Path $root 'guard_probe.exe') install $target 17898
    if ($LASTEXITCODE -ne 0) { throw 'Guard installation failed; recovery may be needed.' }
    $installed = $true
    & (Join-Path $root 'guard_probe.exe') check $target 17898
    if ($LASTEXITCODE -ne 0) { throw 'Guard definition verification failed.' }
    & $target tcp4 '1.1.1.1:80'
    if ($LASTEXITCODE -eq 0) { throw 'Direct connection unexpectedly succeeded.' }
    & $target proxy '127.0.0.1:17898'
    if ($LASTEXITCODE -ne 0) { throw 'Authorized test proxy request failed.' }
    $result = 0
} catch { Write-Host "ERROR: $_" } finally {
    if ($installed) {
        & (Join-Path $root 'guard_probe.exe') remove $target 17898
        if ($LASTEXITCODE -ne 0) { Write-Host 'ERROR: component cleanup failed'; $result = 1 }
    }
    Write-Host "Guard component test exit: $result"
    Stop-Transcript | Out-Null
}
exit $result
