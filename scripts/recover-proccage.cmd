@echo off
rem 双击入口：以管理员身份运行独立恢复脚本。
rem
rem 为什么需要提权：删除防火墙规则和计划任务需要管理员权限。脚本本身不碰
rem Clash、系统代理或 TUN，也不结束用户的应用，所以提权范围仅限这两项清理。
rem
rem 为什么先预览：直接删规则会让仍在运行的受管应用立刻断网，双击后先看到
rem 清单再确认，比事后发现更安全。

setlocal
set "SCRIPT=%~dp0recover-proccage.ps1"

if not exist "%SCRIPT%" (
    echo 找不到 recover-proccage.ps1，请确认它与本文件在同一目录。
    pause
    exit /b 1
)

echo 正在请求管理员权限...
powershell -NoProfile -ExecutionPolicy Bypass -Command ^
  "Start-Process -FilePath 'powershell.exe' -Verb RunAs -ArgumentList '-NoProfile','-ExecutionPolicy','Bypass','-NoExit','-File','\"%SCRIPT%\"'"

if errorlevel 1 (
    echo.
    echo 提权被取消或失败。你可以右键本文件选择“以管理员身份运行”。
    pause
)
endlocal
