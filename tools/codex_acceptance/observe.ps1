param([int]$MaxMinutes = 15)
$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$outputDir = Join-Path $env:LOCALAPPDATA 'ProcCage\acceptance'
New-Item -ItemType Directory -Force -Path $outputDir | Out-Null
$log = Join-Path $outputDir ('codex-observe-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
$deadline = (Get-Date).AddMinutes($MaxMinutes)
$seen = @{}
$lastGuard = @{}
$nextGuardCheck = [DateTime]::MinValue
$lastActors = ''
$started = $false
function Record([string]$message) { Add-Content -LiteralPath $log -Value ((Get-Date -Format 'o') + ' ' + $message) -Encoding UTF8 }
Record 'Read-only observer started. Snapshots are evidence only, not a protection or no-leak verdict.'
Record 'This observer does not start Codex, install rules, stop processes or trigger faults.'
try {
    while ((Get-Date) -lt $deadline) {
        $processes = @(Get-CimInstance Win32_Process)
        $actors = @($processes | Where-Object { $_.Name -match '^(ProcCage.*|verge-mihomo|mihomo|codex-windows-sandbox-service)\.exe$' } | ForEach-Object { "$($_.Name):$($_.ProcessId)" } | Sort-Object) -join ','
        if ($actors -ne $lastActors) { Record "procCage_and_core_processes=$actors"; $lastActors = $actors }
        $tracked = @{}
        foreach ($p in $processes) {
            if ($p.Name -ieq 'Codex.exe' -or ($p.ExecutablePath -and $p.ExecutablePath -match '\\WindowsApps\\OpenAI\.Codex_')) {
                $tracked[[int]$p.ProcessId] = $p
            }
        }
        # Include descendants visible in this snapshot. A process whose parent
        # already exited may be missed; do not interpret absence as coverage.
        do {
            $changed = $false
            foreach ($p in $processes) {
                if (-not $tracked.ContainsKey([int]$p.ProcessId) -and $tracked.ContainsKey([int]$p.ParentProcessId)) {
                    $tracked[[int]$p.ProcessId] = $p; $changed = $true
                }
            }
        } while ($changed)
        if ($tracked.Count -gt 0) {
            $started = $true
            foreach ($id in $tracked.Keys) {
                $p = $tracked[$id]
                $identity = "$id|$($p.CreationDate)"
                if (-not $seen.ContainsKey($identity)) {
                    Record "process pid=$id parent=$($p.ParentProcessId) name=$($p.Name) path=$($p.ExecutablePath)"
                    $seen[$identity] = $true
                }
                if ((Get-Date) -ge $nextGuardCheck) {
                    $checker = Join-Path $root 'guard_status.exe'
                    if ($p.ExecutablePath -and (Test-Path -LiteralPath $checker)) {
                        $savedPreference = $ErrorActionPreference
                        $ErrorActionPreference = 'Continue'
                        try { $status = & $checker $p.ExecutablePath 2>&1 | Out-String }
                        finally { $ErrorActionPreference = $savedPreference }
                        $status = $status.Trim()
                    } else { $status = 'unavailable' }
                    if (-not $lastGuard.ContainsKey($identity) -or $lastGuard[$identity] -ne $status) {
                        Record "wfp_definition_snapshot pid=$id $status"
                        $lastGuard[$identity] = $status
                    }
                }
            }
            if ((Get-Date) -ge $nextGuardCheck) { $nextGuardCheck = (Get-Date).AddSeconds(10) }
            $tcp = @(Get-NetTCPConnection -ErrorAction SilentlyContinue | Where-Object { $tracked.ContainsKey([int]$_.OwningProcess) })
            foreach ($c in $tcp) { Record "tcp pid=$($c.OwningProcess) state=$($c.State) local=$($c.LocalAddress):$($c.LocalPort) remote=$($c.RemoteAddress):$($c.RemotePort)" }
        } elseif ($started) {
            Record 'No currently observed Codex process remains; capture stopped.'
            break
        }
        Start-Sleep -Seconds 2
    }
} catch { Record "ERROR: $($_.Exception.Message)"; throw } finally {
    Record 'Capture ended. UDP, system DNS, short-lived processes and packets between samples may be absent.'
    Write-Host "Local observation log: $log"
    Write-Host 'Snapshots do not establish full protection. Close this window after noting the location.'
}
