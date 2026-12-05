param([ValidateSet('systemdns','dnsansi','dnsex','dnsexasync','dnsqueryw','dnsquerya','dnsqueryutf8','childdns')][string]$Mode='systemdns', [string]$HookDll='')
$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$project = Split-Path (Split-Path $root -Parent) -Parent
$stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$log = Join-Path $root ("dns-hook-$stamp.log")
$driverLog = Join-Path $root ("dns-hook-driver-$stamp.log")
$marker = Join-Path $root ("dns-record-result-$stamp.txt")
Start-Transcript -Path $log -Force | Out-Null
$installed = $false
$result = 1
try {
    Set-Location -LiteralPath $project
    Write-Host "Hook DNS observation: $Mode"
    $installed = $true
    & (Join-Path $root 'wfp_verify_checked.exe') setup
    if ($LASTEXITCODE -ne 0) { throw 'Rule installation failed.' }
    $name = 'proccage-' + [Guid]::NewGuid().ToString('N') + '.example.com'
    $start = (Get-Date).AddSeconds(-1)
    $hookLog = if ($HookDll) { Join-Path (Split-Path $HookDll -Parent) 'proccage_hook.log' } else { Join-Path $project 'build\bin\bin\proccage_hook.log' }
    $beforeLines = if (Test-Path -LiteralPath $hookLog) { @(Get-Content -LiteralPath $hookLog).Count } else { 0 }
    $targetArgs = "$Mode $name"
    if ($Mode -in @('dnsquerya','dnsqueryutf8','childdns')) { $targetArgs += " $marker" }
    $arguments = @('-exe', (Join-Path $root 'test_protection.exe'), '-args', $targetArgs, '-wait', '3s', '-log', $driverLog)
    if ($HookDll) { $arguments += @('-dll', $HookDll) }
    & (Join-Path $root 'stage1verify.exe') @arguments
    if ($LASTEXITCODE -ne 0) { throw 'Hook launcher did not complete.' }
    $line = Get-Content -LiteralPath $driverLog | Where-Object { $_ -match 'launched pid=([0-9]+) with hook injected' } | Select-Object -First 1
    if (-not $line -or $line -notmatch 'pid=([0-9]+)') { throw 'Target PID not recorded.' }
    if ($Mode -in @('dnsquerya','dnsqueryutf8','childdns') -and -not (Test-Path -LiteralPath $marker)) { throw 'DNS record was not returned and freed.' }
    $targetPid = [int]$Matches[1]
    Start-Sleep -Seconds 2
    $events = @(Get-WinEvent -FilterHashtable @{LogName='Microsoft-Windows-DNS-Client/Operational'; Id=3006,3008; StartTime=$start} -ErrorAction SilentlyContinue | Where-Object { $_.ProcessId -eq $targetPid })
    Write-Host "DNS client events for hook-injected test PID $targetPid`: $($events.Count)"
    if ($Mode -eq 'childdns') {
        $newLines = @(Get-Content -LiteralPath $hookLog | Select-Object -Skip $beforeLines)
        $childLine = $newLines | Where-Object { $_ -match 'CreateProcessW child pid=([0-9]+)' } | Select-Object -First 1
        if (-not $childLine -or $childLine -notmatch 'pid=([0-9]+)') { throw 'Hooked child PID not found in the new log segment.' }
        $childPid = [int]$Matches[1]
        $childEvents = @(Get-WinEvent -FilterHashtable @{LogName='Microsoft-Windows-DNS-Client/Operational'; Id=3006,3008; StartTime=$start} -ErrorAction SilentlyContinue | Where-Object { $_.ProcessId -eq $childPid })
        Write-Host "DNS client events for hooked child PID $childPid`: $($childEvents.Count)"
    }
    Write-Host 'A missing event is not proof of complete DNS protection or hook coverage.'
    $result = 0
} catch { Write-Host "ERROR: $_" } finally {
    if (Test-Path -LiteralPath $marker) { Remove-Item -LiteralPath $marker -ErrorAction SilentlyContinue }
    if ($installed) { & (Join-Path $root 'wfp_verify_checked.exe') cleanup; if ($LASTEXITCODE -ne 0) { Write-Host 'ERROR: cleanup failed'; $result = 1 } }
    Write-Host "DNS hook observation exit: $result"
    Stop-Transcript | Out-Null
}
exit $result
