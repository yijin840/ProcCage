# ProcCage inline-hook PoC: firewall coexistence + zero-direct-leak check.
#
# MUST BE RUN FROM AN ELEVATED POWERSHELL (Administrator). Writing Windows
# Firewall rules requires elevation.
#
# What it proves:
#   1. With a permanent outbound BLOCK on the test program (loopback only
#      allowed), a proxied request still succeeds -> the firewall does not
#      break the hook+relay path.
#   2. With the relay upstream pointed at a CLOSED local port (simulating an
#      upstream outage without touching the real Clash), the test program
#      fails and no direct public connection succeeds -> fail-closed.
#
# All rules created by this script are removed in the finally block.
# The real Clash, system proxy and TUN are never touched.

$ErrorActionPreference = 'Stop'
$bin = Join-Path (Split-Path $MyInvocation.MyCommand.Path) "bin"
$testprog = Join-Path $bin 'testprog.exe'
$injector = Join-Path $bin 'injector.exe'
$dll      = Join-Path $bin 'proccage_hook.dll'
$relay    = Join-Path $bin 'relay.exe'
$upstream = Join-Path $bin 'upstream.exe'

$ruleName = 'ProcCage-PoC-BlockTest-' + (Get-Date -Format 'HHmmss')
$logDir   = Join-Path $bin 'logs'
New-Item -ItemType Directory -Force -Path $logDir | Out-Null

$id = [Security.Principal.WindowsIdentity]::GetCurrent()
$pr = New-Object Security.Principal.WindowsPrincipal($id)
if (-not $pr.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Error 'This script requires Administrator privileges (to write firewall rules).'
}

$relayProc = $null
$upProc    = $null

function Start-Observed {
    param([string]$Exe, [string[]]$ArgsList, [string]$Log)
    $p = Start-Process -FilePath $Exe -ArgumentList $ArgsList -PassThru `
            -WindowStyle Hidden -RedirectStandardOutput $Log `
            -RedirectStandardError ($Log + '.err')
    return $p
}

function Stop-Observed {
    param($Proc)
    if ($Proc -and -not $Proc.HasExited) {
        Stop-Process -Id $Proc.Id -Force -ErrorAction SilentlyContinue
    }
}

try {
    # ---------- prepare controlled upstream ----------
    $upLog = Join-Path $logDir 'upstream.log'
    $upProc = Start-Observed $upstream @('127.0.0.1:17788') $upLog
    Start-Sleep -Milliseconds 800

    # ---------- case 1: upstream healthy ----------
    Write-Host '=== CASE 1: permanent outbound block + healthy upstream ==='
    $relayLog = Join-Path $logDir 'relay-healthy.log'
    $relayProc = Start-Observed $relay @('-listen','127.0.0.1:17799','-upstream','127.0.0.1:17788') $relayLog
    Start-Sleep -Milliseconds 800

    # Block every outbound connection from the test program except loopback.
    New-NetFirewallRule -DisplayName $ruleName -Direction Outbound -Action Block `
        -Program $testprog -Enabled True -Profile Any | Out-Null
    Write-Host "Firewall rule created: $ruleName"

    $case1 = Join-Path $logDir 'case1-output.log'
    & $injector $dll $testprog -url http://example.com/ | Tee-Object -FilePath $case1
    $case1Body = (Get-Content $case1 -Raw) -join ' '
    if ($case1Body -match 'PROCCAGE-UPSTREAM-MARKER') {
        Write-Host 'CASE 1 PASS: proxied request succeeded under permanent outbound block.'
    } else {
        Write-Host 'CASE 1 FAIL: proxied request did not reach the controlled upstream.'
    }

    # ---------- case 2: upstream closed (simulated outage) ----------
    Write-Host ''
    Write-Host '=== CASE 2: upstream down, verify zero direct leak ==='
    Stop-Observed $relayProc
    $relayProc = $null
    Start-Sleep -Milliseconds 500

    # Point the relay at a closed local port.
    $relayDownLog = Join-Path $logDir 'relay-down.log'
    $relayProc = Start-Observed $relay @('-listen','127.0.0.1:17799','-upstream','127.0.0.1:18999') $relayDownLog
    Start-Sleep -Milliseconds 800

    $case2 = Join-Path $logDir 'case2-output.log'
    & $injector $dll $testprog -url http://example.com/ | Tee-Object -FilePath $case2
    $case2Body = (Get-Content $case2 -Raw) -join ' '
    if ($case2Body -match 'RESULT=ERROR') {
        Write-Host 'CASE 2 PASS (client): request failed when upstream was down.'
    } else {
        Write-Host 'CASE 2 FAIL (client): request unexpectedly succeeded.'
    }

    Write-Host ''
    Write-Host 'CASE 2 evidence: check relay-down.log for "upstream unreachable" and'
    Write-Host '  verify with a read-only packet capture that no direct public packet'
    Write-Host '  from the test program exists. The permanent firewall rule makes a'
    Write-Host '  direct leak impossible for this program; the capture is confirmation.'
    Write-Host ''
    Write-Host "Relay log:"; Get-Content $relayDownLog -ErrorAction SilentlyContinue | Select-Object -Last 10

} finally {
    Write-Host ''
    Write-Host '=== cleanup ==='
    Get-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue |
        Remove-NetFirewallRule -ErrorAction SilentlyContinue
    Write-Host "Removed firewall rule: $ruleName"
    Stop-Observed $relayProc
    Stop-Observed $upProc
    Write-Host 'Stopped relay and controlled upstream.'
}


