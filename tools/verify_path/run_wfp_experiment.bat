@echo off
setlocal
chcp 65001 >nul

echo This legacy experiment is disabled: the existing executable is stale and
echo cleanup and verification do not yet report all failures reliably.
echo Do not install WFP rules with this script until it has been repaired.
exit /b 1

echo ============================================
echo ProcCage WFP 故障保护实验
echo ============================================
echo.

net session >nul 2>&1
if %errorlevel% neq 0 (
    echo [阻塞] 需要管理员权限
    echo 请右键此脚本 - 以管理员身份运行
    pause
    exit /b 1
)

cd /d "D:\workspace\projects\ProcCage\tools\verify_path"

echo [1/3] 清理可能存在的旧规则...
wfp_verify.exe cleanup

echo.
echo [2/3] 创建 WFP 规则...
wfp_verify.exe setup
if %errorlevel% neq 0 (
    echo [失败] 规则创建失败
    pause
    exit /b 1
)

echo.
echo [3/3] 验证保护效果...
echo.
echo --- 注意：独立 Mihomo 需运行在 127.0.0.1:17898 ---
echo.
wfp_verify.exe verify

echo.
echo ============================================
echo 实验完成
echo 保护规则为持久化规则，进程退出后仍有效
echo 清理命令: wfp_verify.exe cleanup
echo ============================================
pause
