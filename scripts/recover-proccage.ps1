<#
.SYNOPSIS
    ProcCage 独立安全恢复脚本。

.DESCRIPTION
    用于主程序无法打开、或卸载前需要一键清理的场景。它只处理**确认属于
    ProcCage 的资源**：

        · 名称以 ProcCage- 开头的 Windows 防火墙规则
        · 名为 ProcCage 的开机计划任务

    它不会关闭 Clash、不会修改系统代理或 TUN、不会删除受管应用的任何文件，
    也不会强杀用户正在运行的程序。

    之所以独立存在：如果主界面无法启动，用户就没有任何入口去移除可能残留的
    出站阻断规则，而此时这些规则会让应用完全无法联网。这个脚本是那条退路。

.PARAMETER WhatIf
    只报告将要清理的内容，不实际删除。推荐先跑这一遍。

.PARAMETER Yes
    跳过交互确认。用于无人值守的卸载流程。

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\recover-proccage.ps1 -WhatIf

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\recover-proccage.ps1
#>
[CmdletBinding()]
param(
    [switch]$Yes
)

$ErrorActionPreference = 'Stop'

function Write-Head($text) {
    Write-Host ''
    Write-Host "== $text ==" -ForegroundColor Cyan
}

# ProcCage 拥有的规则前缀。Guard 是当前版本，Emergency 是旧版本的残留，
# 两者都必须清理，否则升级后会留下无人认领的阻断规则。
$prefixes = @('ProcCage-Guard-', 'ProcCage-Emergency-')
$taskName = 'ProcCage'

Write-Head 'ProcCage 独立恢复'
Write-Host '本脚本只清理 ProcCage 自己的防火墙规则和开机任务。'
Write-Host '不会关闭 Clash，不会改系统代理 / TUN，不会结束你的应用。'

# ---- 1. 检查受管进程是否仍在运行 ----
Write-Head '检查受管进程'

# 从配置里读取受管应用，判断它们是否仍在运行。这里只读不写。
$managedNames = @()
$configPath = Join-Path $PSScriptRoot 'data\config.json'
if (Test-Path $configPath) {
    try {
        $cfg = Get-Content $configPath -Raw -Encoding UTF8 | ConvertFrom-Json
        foreach ($app in $cfg.apps) {
            foreach ($p in $app.processes) { if ($p) { $managedNames += $p } }
            if ($app.exe_path) { $managedNames += (Split-Path $app.exe_path -Leaf) }
        }
        $managedNames = $managedNames | Sort-Object -Unique
    } catch {
        Write-Host "配置读取失败，将跳过进程检查：$($_.Exception.Message)" -ForegroundColor Yellow
    }
} else {
    Write-Host '未找到配置（可能已删除），跳过进程检查。'
}

$running = @()
foreach ($name in $managedNames) {
    $p = Get-Process -Name ([System.IO.Path]::GetFileNameWithoutExtension($name)) -ErrorAction SilentlyContinue
    if ($p) { $running += $p }
}

if ($running.Count -gt 0) {
    Write-Host '以下受管应用仍在运行：' -ForegroundColor Yellow
    $running | Select-Object Id, ProcessName | Format-Table -AutoSize | Out-String | Write-Host
    Write-Host '请先保存工作并正常关闭它们。清理规则后这些应用将失去网络访问。' -ForegroundColor Yellow
} else {
    Write-Host '没有检测到受管应用在运行。' -ForegroundColor Green
}

# ---- 2. 列出将要清理的规则 ----
Write-Head 'ProcCage 防火墙规则'

$rules = @()
foreach ($prefix in $prefixes) {
    $rules += Get-NetFirewallRule -DisplayName "$prefix*" -ErrorAction SilentlyContinue
}

if ($rules.Count -eq 0) {
    Write-Host '没有发现 ProcCage 规则，无需清理。' -ForegroundColor Green
} else {
    Write-Host "发现 $($rules.Count) 条规则："
    $rules | Select-Object DisplayName, Direction, Action, Enabled |
        Format-Table -AutoSize | Out-String | Write-Host
}

# ---- 3. 检查开机任务 ----
Write-Head '开机计划任务'
$task = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
if ($task) {
    Write-Host "发现任务：$taskName（状态 $($task.State)）"
} else {
    Write-Host "没有发现 $taskName 任务。" -ForegroundColor Green
}

# ---- 4. 执行 ----
if ($rules.Count -eq 0 -and -not $task) {
    Write-Head '完成'
    Write-Host '没有需要清理的资源。' -ForegroundColor Green
} elseif ($WhatIf) {
    Write-Head '预览模式'
    Write-Host '未做任何修改。去掉 -WhatIf 参数即可实际清理。' -ForegroundColor Yellow
} else {
    if (-not $Yes) {
        Write-Head '确认'
        Write-Host '即将删除上面列出的 ProcCage 规则与开机任务。'
        $answer = Read-Host '输入 yes 继续，其他任意键取消'
        if ($answer -ne 'yes') {
            Write-Host '已取消，未做任何修改。' -ForegroundColor Yellow
            exit 1
        }
    }

    foreach ($rule in $rules) {
        try {
            Remove-NetFirewallRule -Name $rule.Name -ErrorAction Stop
            Write-Host "已删除规则：$($rule.DisplayName)"
        } catch {
            Write-Host "删除规则失败：$($rule.DisplayName) — $($_.Exception.Message)" -ForegroundColor Red
        }
    }
    if ($task) {
        try {
            Unregister-ScheduledTask -TaskName $taskName -Confirm:$false -ErrorAction Stop
            Write-Host "已删除开机任务：$taskName"
        } catch {
            Write-Host "删除任务失败：$($_.Exception.Message)" -ForegroundColor Red
        }
    }

    Write-Head '完成'
    # 复查，确认真的清理干净了，而不是只报告成功。
    $left = 0
    foreach ($prefix in $prefixes) {
        $left += @(Get-NetFirewallRule -DisplayName "$prefix*" -ErrorAction SilentlyContinue).Count
    }
    if ($left -eq 0) {
        Write-Host 'ProcCage 规则已全部移除。' -ForegroundColor Green
    } else {
        Write-Host "仍有 $left 条规则残留，请以管理员身份重新运行。" -ForegroundColor Red
        exit 2
    }
}

# ---- 5. Clash 扩展脚本恢复说明 ----
Write-Head 'Clash 扩展脚本恢复'

@'
如需恢复 Clash 侧的改动（ProcCage 从不主动修改你的订阅，以下操作由你手动完成）：

1. 打开 Clash Verge → 设置 → 全局扩展脚本
2. 删除 ProcCage 的脚本片段（包含 "ProcCage-Node" 与端口 7898 的那段）
   如果你同时保留了自己的其他扩展脚本，只删除 ProcCage 的部分，不要整段清空
3. 保存后，在「订阅」里对当前订阅点一次「刷新」或重新应用
4. 确认 7898 端口不再监听：在终端执行
       netstat -ano | findstr :7898
   没有输出即表示已恢复

说明：ProcCage 不会读写你的订阅 YAML，也不会改系统代理或 TUN 设置。
'@ | Write-Host

Write-Host ''
Write-Host '恢复脚本结束。' -ForegroundColor Cyan
