@echo off
set HTTP_PROXY=http://127.0.0.1:17898
set HTTPS_PROXY=http://127.0.0.1:17898
set ALL_PROXY=socks5://127.0.0.1:17898
set NO_PROXY=
set ELECTRON_ENABLE_LOGGING=1

echo 代理环境变量已设置:
echo HTTP_PROXY=%HTTP_PROXY%
echo HTTPS_PROXY=%HTTPS_PROXY%
echo ALL_PROXY=%ALL_PROXY%
echo.
echo 启动 Antigravity...

start "" "C:\Users\w7141\AppData\Local\Microsoft\WindowsApps\Antigravity.exe"
