param([ValidateSet('systemdns','dnsansi','dnsex','dnsexasync','dnsqueryw','dnsquerya','dnsqueryutf8')][string]$Mode='systemdns')
$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$log = Join-Path $root ('dns-observation-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
Start-Transcript -Path $log -Force | Out-Null
$installed = $false
$result = 1
function Observe-TestDns {
    $name = 'proccage-' + [Guid]::NewGuid().ToString('N') + '.example.com'
    $start = (Get-Date).AddSeconds(-1)
    $p = Start-Process -FilePath (Join-Path $root 'test_protection.exe') -ArgumentList @($Mode, $name) -WindowStyle Hidden -PassThru
    $pidForTest = $p.Id
    $p.WaitForExit()
    Start-Sleep -Seconds 2
    $events = @(Get-WinEvent -FilterHashtable @{LogName='Microsoft-Windows-DNS-Client/Operational'; Id=3006,3008; StartTime=$start} -ErrorAction SilentlyContinue | Where-Object { $_.ProcessId -eq $pidForTest })
    Write-Host "DNS client events for test PID $pidForTest`: $($events.Count)"
    return $events.Count
}
try {
    Set-Location -LiteralPath $root
    if (-not (Get-WinEvent -ListLog 'Microsoft-Windows-DNS-Client/Operational').IsEnabled) { throw 'DNS Client operational log is disabled; no logging settings were changed.' }
    Write-Host "Baseline DNS observation: $Mode"
    $baseline = Observe-TestDns
    if ($baseline -eq 0) { throw 'No baseline events; DNS observation is inconclusive.' }
    $installed = $true
    & .\wfp_verify_checked.exe setup
    if ($LASTEXITCODE -ne 0) { throw 'Rule installation failed.' }
    Write-Host 'DNS observation with the test executable guarded'
    $guarded = Observe-TestDns
    if ($guarded -gt 0) { Write-Host 'Observed a system DNS request from the guarded test process; this is not evidence of DNS protection.' }
    else { Write-Host 'No guarded event observed; this alone does not prove no DNS leak.' }
    $result = 0
} catch { Write-Host "ERROR: $_" } finally {
    if ($installed) { & .\wfp_verify_checked.exe cleanup; if ($LASTEXITCODE -ne 0) { Write-Host 'ERROR: cleanup failed'; $result = 1 } }
    Write-Host "DNS observation exit: $result"
    Stop-Transcript | Out-Null
}
exit $result
