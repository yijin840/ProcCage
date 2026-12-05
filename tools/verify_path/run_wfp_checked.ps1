$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$log = Join-Path $root ('wfp-experiment-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
Start-Transcript -Path $log -Force | Out-Null
$attemptedSetup = $false
$result = 1
try {
    if (-not ([Security.Principal.WindowsPrincipal] [Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Administrator token required.'
    }
    Set-Location -LiteralPath $root
    Write-Host 'Baseline: test program before installing experimental rules'
    & .\test_protection.exe
    if ($LASTEXITCODE -ne 0) { throw "Baseline program failed: $LASTEXITCODE" }
    Write-Host 'Installing experiment rules; any partial installation will be cleaned up.'
    $attemptedSetup = $true
    & .\wfp_verify_checked.exe setup
    if ($LASTEXITCODE -ne 0) { throw "Rule installation failed: $LASTEXITCODE" }
    Write-Host 'Protected: repeat test from a separate process'
    & .\test_protection.exe
    if ($LASTEXITCODE -ne 0) { throw "Protected program failed: $LASTEXITCODE" }
    Write-Host 'Unmanaged control: connect to the same IPv4 endpoint from PowerShell'
    $control = New-Object System.Net.Sockets.TcpClient
    try {
        $pending = $control.BeginConnect('1.1.1.1', 80, $null, $null)
        if (-not $pending.AsyncWaitHandle.WaitOne(3000)) { throw 'control connection timed out' }
        $control.EndConnect($pending)
        Write-Host 'Unmanaged control connected.'
    } finally {
        $control.Close()
    }
    $result = 0
} catch {
    Write-Host "ERROR: $_"
} finally {
    if ($attemptedSetup) {
        Write-Host 'Removing only the experiment GUIDs'
        & .\wfp_verify_checked.exe cleanup
        if ($LASTEXITCODE -ne 0) {
            Write-Host 'ERROR: cleanup failed; experiment resources may remain.'
            $result = 1
        }
    }
    Write-Host "Experiment runner exit: $result. Outcomes require independent inspection."
    Stop-Transcript | Out-Null
}
exit $result
