$ErrorActionPreference = "Stop"
Push-Location "$PSScriptRoot\..\out"
try {
    $sources = (Get-ChildItem ..\src\*.c).FullName
    gcc -DPROXYBRIDGE_EXPORTS -I../src -I../include ../tests/webview_host.c @sources -L. -lWinDivert -lws2_32 -liphlpapi -o host_test.exe
    if ($LASTEXITCODE) { throw "Test build failed" }
    Copy-Item host_test.exe msedgewebview2.exe -Force
    & .\host_test.exe
    if ($LASTEXITCODE) { throw "WebView2 test failed" }
} finally {
    Pop-Location
}
