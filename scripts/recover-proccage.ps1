<#
.SYNOPSIS
    ProcCage 独立安全恢复脚本。

.DESCRIPTION
    用于主程序无法打开、或卸载前需要一键清理的场景。它只处理**确认属于
    ProcCage 的资源**：

        · 名称以 ProcCage- 开头、且带有 ProcCage 归属标记的 Windows 防火墙规则
        · 名为 ProcCage 的开机计划任务

    它不会关闭 Clash、不会修改系统代理或 TUN、不会删除受管应用的任何文件，
    也不会结束用户正在运行的程序。

    为什么独立存在：如果主界面无法启动，用户就没有任何入口去移除可能残留的
    出站阻断规则，而此时这些规则会让应用无法联网。这个脚本是那条退路。

.PARAMETER WhatIf
    只打印将要执行的操作，不做任何修改。推荐先跑这一遍。

.PARAMETER Yes
    跳过交互确认。注意：它**不能**绕过安全检查。检测到受管进程仍在运行、
    配置损坏或无法确认安全状态时，脚本会拒绝清理，-Yes 也照旧拒绝。

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\recover-proccage.ps1 -WhatIf

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\recover-proccage.ps1
#>
[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [switch]$Yes
)

$ErrorActionPreference = 'Stop'

function Write-Head($text) {
    Write-Host ''
    Write-Host "== $text ==" -ForegroundColor Cyan
}

# ProcCage 拥有的规则前缀。Guard 是当前版本，Emergency 是旧版本残留。
$prefixes = @('ProcCage-Guard-', 'ProcCage-Emergency-')
$taskName = 'ProcCage'
# 归属标记。前缀只能证明名称形状，不能证明来源：别的工具也可能恰好用这个
# 前缀，或者用户手工建过同名规则。描述里的标记是创建端写入、清理端核验的
# 共同契约。
$ownerTag = 'ProcCage-managed'

Write-Head 'ProcCage 独立恢复'
Write-Host '本脚本只清理 ProcCage 自己的防火墙规则和开机任务。'
Write-Host '不会关闭 Clash，不会改系统代理 / TUN，不会结束你的应用。'

if ($WhatIfPreference) {
    Write-Host '当前为预览模式（-WhatIf）：不会做任何修改。' -ForegroundColor Yellow
}

# ---- 1. 安全门禁 ----
#
# 这一段决定“能不能清理”，与“要不要询问”是两件事。-Yes 只跳过询问，
# 不跳过这里。清理规则会让仍在运行的受管应用立刻恢复非受控直连，所以只要
# 安全状态无法确认，就必须拒绝，而不是照做。
Write-Head '安全检查'

$refusal = $null
$configPath = Join-Path $PSScriptRoot 'data\config.json'

if (-not (Test-Path $configPath)) {
    # 配置缺失但系统里可能还有规则：无法知道这些规则在保护什么。
    $existing = @()
    foreach ($prefix in $prefixes) {
        $existing += Get-NetFirewallRule -DisplayName "$prefix*" -ErrorAction SilentlyContinue
    }
    if ($existing.Count -gt 0) {
        $refusal = "配置不存在，但系统中仍有 $($existing.Count) 条 ProcCage 规则；无法确认它们保护哪些应用。请先恢复配置，或确认受管应用已关闭后手动清理。"
    } else {
        Write-Host '未找到配置，也没有残留规则，无需清理。' -ForegroundColor Green
    }
} else {
    try {
        $cfg = Get-Content $configPath -Raw -Encoding UTF8 | ConvertFrom-Json
    } catch {
        # 损坏的配置不能当作“没有受管应用”。
        $refusal = "配置无法解析（$($_.Exception.Message)），无法确认受管应用状态。"
    }

    if (-not $refusal) {
        $paths = @()
        foreach ($app in $cfg.apps) {
            if ($app.exe_path) { $paths += $app.exe_path }
        }
        $paths = $paths | Where-Object { $_ } | Sort-Object -Unique

        if ($paths.Count -eq 0) {
            Write-Host '配置中没有受管应用。' -ForegroundColor Green
        } else {
            $running = @()
            foreach ($p in $paths) {
                if (Test-Path $p) {
                    $procName = [System.IO.Path]::GetFileNameWithoutExtension($p)
                    $found = Get-Process -Name $procName -ErrorAction SilentlyContinue |
                        Where-Object { $_.Path -and ($_.Path -ieq $p) }
                    if ($found) { $running += $found }
                }
            }
            if ($running.Count -gt 0) {
                Write-Host '以下受管应用仍在运行：' -ForegroundColor Yellow
                $running | Select-Object Id, ProcessName, Path | Format-Table -AutoSize | Out-String | Write-Host
                $refusal = "受管应用仍在运行。清理规则会让它们立刻恢复非受控直连（而不是失去网络）。请先保存工作并正常关闭，再重新运行本脚本。"
            } else {
                Write-Host '没有受管应用在运行。' -ForegroundColor Green
            }
        }
    }
}

if ($refusal) {
    Write-Head '已拒绝清理'
    Write-Host $refusal -ForegroundColor Red
    Write-Host '未做任何修改。' -ForegroundColor Yellow
    exit 3
}

# ---- 2. 收集并核验归属 ----
Write-Head 'ProcCage 防火墙规则'

$rules = @()
foreach ($prefix in $prefixes) {
    $candidates = Get-NetFirewallRule -DisplayName "$prefix*" -ErrorAction SilentlyContinue
    foreach ($r in $candidates) {
        # 归属校验：前缀 + 创建端写入的描述标记。缺少标记的规则不计入自动
        # 清理范围，避免误删恰好同名的其他工具规则。
        if ($r.Description -and $r.Description -like "*$ownerTag*") {
            $rules += $r
        } else {
            Write-Host "跳过（缺少归属标记）：$($r.DisplayName)" -ForegroundColor Yellow
        }
    }
}

if ($rules.Count -eq 0) {
    Write-Host '没有发现带归属标记的 ProcCage 规则。' -ForegroundColor Green
} else {
    Write-Host "发现 $($rules.Count) 条规则："
    $rules | Select-Object DisplayName, Direction, Action, Enabled |
        Format-Table -AutoSize | Out-String | Write-Host
}

# ---- 3. 开机任务 ----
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
    exit 0
}

if (-not $WhatIfPreference -and -not $Yes) {
    Write-Head '确认'
    Write-Host '即将删除上面列出的 ProcCage 规则与开机任务。'
    $answer = Read-Host '输入 yes 继续，其他任意键取消'
    if ($answer -ne 'yes') {
        Write-Host '已取消，未做任何修改。' -ForegroundColor Yellow
        exit 1
    }
}

$failed = 0
foreach ($rule in $rules) {
    $target = $rule.DisplayName
    if ($PSCmdlet.ShouldProcess($target, '删除 ProcCage 防火墙规则')) {
        try {
            Remove-NetFirewallRule -Name $rule.Name -ErrorAction Stop
            Write-Host "已删除规则：$target"
        } catch {
            # 不吞掉错误：删除失败必须让退出码反映出来。
            Write-Host "删除规则失败：$target — $($_.Exception.Message)" -ForegroundColor Red
            $failed++
        }
    }
}

if ($task) {
    if ($PSCmdlet.ShouldProcess($taskName, '删除 ProcCage 开机任务')) {
        try {
            Unregister-ScheduledTask -TaskName $taskName -Confirm:$false -ErrorAction Stop
            Write-Host "已删除开机任务：$taskName"
        } catch {
            Write-Host "删除任务失败：$($_.Exception.Message)" -ForegroundColor Red
            $failed++
        }
    }
}

# ---- 5. 复核 ----
Write-Head '复核'

if ($WhatIfPreference) {
    Write-Host '预览模式，未做修改，跳过复核。' -ForegroundColor Yellow
} else {
    $left = 0
    foreach ($prefix in $prefixes) {
        $left += @(Get-NetFirewallRule -DisplayName "$prefix*" -ErrorAction SilentlyContinue |
            Where-Object { $_.Description -and $_.Description -like "*$ownerTag*" }).Count
    }
    $taskLeft = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue

    if ($left -eq 0 -and -not $taskLeft -and $failed -eq 0) {
        Write-Host '复核通过：规则与开机任务均已移除。' -ForegroundColor Green
    } else {
        Write-Host "复核未通过：剩余规则 $left 条，任务存在=$([bool]$taskLeft)，删除失败 $failed 项。" -ForegroundColor Red
        Write-Host '请以管理员身份重新运行。' -ForegroundColor Yellow
        exit 2
    }
}

# ---- 6. Clash 扩展脚本恢复说明 ----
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
