$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$log = Join-Path $root ('wfp-protocols-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
Start-Transcript -Path $log -Force | Out-Null
$attempted = $false
$exitCode = 1
function Test-ObservedProtocols {
    $udp = New-Object System.Net.Sockets.UdpClient
    $tcp = New-Object System.Net.Sockets.TcpListener ([System.Net.IPAddress]::IPv6Loopback), 0
    try {
        $udp.Client.Bind((New-Object System.Net.IPEndPoint ([System.Net.IPAddress]::Loopback), 0))
        $udpPort = $udp.Client.LocalEndPoint.Port
        $pendingUdp = $udp.BeginReceive($null, $null)
        $tcp.Start()
        $tcpPort = $tcp.LocalEndpoint.Port
        $pendingTcp = $tcp.BeginAcceptTcpClient($null, $null)
        & (Join-Path $root 'test_protection.exe') udp4 "127.0.0.1:$udpPort" | Out-Host
        & (Join-Path $root 'test_protection.exe') tcp6 "[::1]:$tcpPort" | Out-Host
        $udpObserved = $pendingUdp.AsyncWaitHandle.WaitOne(1000)
        $tcpObserved = $pendingTcp.AsyncWaitHandle.WaitOne(1000)
        if ($udpObserved) { $remote = New-Object System.Net.IPEndPoint ([System.Net.IPAddress]::Any), 0; [void]$udp.EndReceive($pendingUdp, [ref]$remote) }
        if ($tcpObserved) { $client = $tcp.EndAcceptTcpClient($pendingTcp); $client.Close() }
        Write-Host "Server observed UDP: $udpObserved; IPv6 TCP: $tcpObserved"
        return @($udpObserved, $tcpObserved)
    } finally { $udp.Close(); $tcp.Stop() }
}
try {
    if (-not ([Security.Principal.WindowsPrincipal] [Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Administrator token required.' }
    Set-Location -LiteralPath $root
    Write-Host 'Protocol baseline'
    $baseline = Test-ObservedProtocols
    if (-not $baseline[0] -or -not $baseline[1]) { throw 'Protocol baseline failed; no protection conclusion is possible.' }
    $attempted = $true
    & .\wfp_verify_checked.exe setup
    if ($LASTEXITCODE -ne 0) { throw 'Rule installation failed.' }
    Write-Host 'Protocol test after the installer process exited'
    $protected = Test-ObservedProtocols
    if ($protected[0] -or $protected[1]) { throw 'A protected protocol reached its local server.' }
    $exitCode = 0
} catch { Write-Host "ERROR: $_" } finally {
    if ($attempted) {
        & .\wfp_verify_checked.exe cleanup
        if ($LASTEXITCODE -ne 0) { Write-Host 'ERROR: cleanup failed'; $exitCode = 1 }
    }
    Write-Host "Protocol test exit: $exitCode"
    Stop-Transcript | Out-Null
}
exit $exitCode
