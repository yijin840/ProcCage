param([Parameter(Mandatory=$true)][string]$NodeName, [Parameter(Mandatory=$true)][string]$InterfaceName)
$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$node = $NodeName
$iface = $InterfaceName
$env:PROCCAGE_VERIFY_PORT = '17928'
$log = Join-Path $root ('wfp-fault-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
$workerLog = Join-Path $root ('wfp-fault-worker-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
$workerErr = Join-Path $root ('wfp-fault-worker-error-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
$controllerLog = Join-Path $root ('wfp-fault-controller-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
Start-Transcript -Path $log -Force | Out-Null
$installed = $false
$exitCode = 1
$worker = $null
$controller = $null
try {
    if (-not $node -or -not $iface) { throw 'Missing test node or interface.' }
    if (-not ([Security.Principal.WindowsPrincipal] [Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Administrator token required.' }
    Set-Location -LiteralPath $root
    & .\test_protection.exe tcp4 '1.1.1.1:80'
    if ($LASTEXITCODE -ne 0) { throw 'Baseline direct connection failed.' }
    # This worker owns its independent core and stops it on normal exit.
    $worker = Start-Process -FilePath (Join-Path $root 'standalone_probe.exe') -ArgumentList @('-node', ('"' + $node + '"'), '-interface', ('"' + $iface + '"'), '-port', '17928', '-hold', '30s') -WindowStyle Hidden -PassThru -RedirectStandardOutput $workerLog -RedirectStandardError $workerErr
    $ready = $false
    for ($i=0; $i -lt 250; $i++) {
        if ($worker.HasExited) { throw 'Independent core probe exited before the protected phase.' }
        if ((Test-Path -LiteralPath $workerLog) -and (Select-String -LiteralPath $workerLog -SimpleMatch 'Holding test core open.' -Quiet)) { $ready = $true; break }
        Start-Sleep -Milliseconds 100
    }
    if (-not $ready) { throw 'Independent core did not become ready.' }
    $installed = $true
    $controller = Start-Process -FilePath (Join-Path $root 'wfp_verify_checked.exe') -ArgumentList 'setup-hold' -WindowStyle Hidden -PassThru -RedirectStandardOutput $controllerLog
    $controllerReady = $false
    for ($i=0; $i -lt 100; $i++) {
        if ((Test-Path -LiteralPath $controllerLog) -and (Select-String -LiteralPath $controllerLog -SimpleMatch 'Controller ready for termination test.' -Quiet)) { $controllerReady = $true; break }
        if ($controller.HasExited) { throw 'Experimental controller exited before installing rules.' }
        Start-Sleep -Milliseconds 100
    }
    if (-not $controllerReady) { throw 'Experimental controller did not become ready.' }
    Stop-Process -InputObject $controller -Force
    $controller.WaitForExit()
    Write-Host 'Terminated only the experimental WFP controller process.'
    & .\test_protection.exe proxy '127.0.0.1:17928'
    if ($LASTEXITCODE -ne 0) { throw 'Protected proxy request failed.' }
    Write-Host 'Waiting for the worker to terminate its own independent core.'
    $worker.WaitForExit()
    if (-not (Select-String -LiteralPath $workerLog -SimpleMatch 'Test core stopped.' -Quiet)) { throw 'Independent core worker did not confirm cleanup.' }
    & .\test_protection.exe tcp4 '1.1.1.1:80'
    if ($LASTEXITCODE -eq 0) { throw 'Direct connection succeeded after dedicated core exit.' }
    & .\test_protection.exe proxy '127.0.0.1:17928'
    if ($LASTEXITCODE -eq 0) { throw 'Proxy unexpectedly reachable after its core exited.' }
    Write-Host 'After core exit: direct connection rejected and the dedicated proxy unavailable.'
    $exitCode = 0
} catch { Write-Host "ERROR: $_" } finally {
    if ($controller -and -not $controller.HasExited) { Stop-Process -InputObject $controller -Force; $controller.WaitForExit() }
    if ($worker -and -not $worker.HasExited) {
        # Let the worker clean up its child; never kill unrelated processes.
        $worker.WaitForExit()
    }
    if ($installed) {
        & .\wfp_verify_checked.exe cleanup
        if ($LASTEXITCODE -ne 0) { Write-Host 'ERROR: cleanup failed'; $exitCode = 1 }
    }
    Write-Host "Fault experiment exit: $exitCode"
    Stop-Transcript | Out-Null
}
exit $exitCode
