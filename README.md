# ProcCage

> **开发预览：保护机制尚未完成真实环境验收，不能保证无泄漏。** 请勿用于依赖防泄漏的场景。

Windows 单应用网络隔离托盘：只让指定应用（Antigravity / ChatGPT / Codex CLI / Chrome AI）经 Clash 节点出口，其余程序保持本地直连；Clash 离线或出口漂移时自动熔断，防止回退本地宽带。

架构：**一壳一引擎**。自己只写 Go + Wails 托盘壳（控制面 + 编排 + 兜底），数据面复用 `ProxyBridge_CLI.exe`（WinDivert 内核引擎，MIT）。不写任何驱动和改包代码。

完整设计依据见 [DESIGN.md](./DESIGN.md)。

## 目录结构

```
ProcCage/
├── build/bin/ProcCage.exe      主程序（已编译）
├── build/bin/bin/              ← 与 ProcCage.exe 同目录下的 bin，放置引擎文件
│   ├── ProxyBridge_CLI.exe
│   ├── ProxyBridgeCore.dll
│   ├── WinDivert.dll
│   └── WinDivert64.sys
├── build/bin/data/             运行时生成
│   ├── config.json
│   └── proccage-*.pbprofile
└── internal/                   Go 源码
```

## 安装

1. 从 `github.com/InterceptSuite/ProxyBridge` 的 Releases 下载 Windows 预编译包（或用官方 GUI 安装器装到 `C:\Program Files\ProxyBridge`）。
2. 把以下 4 个文件复制到 `ProcCage.exe` 所在目录的 `bin/` 子目录（或安装到 `C:\Program Files\ProxyBridge`）：
   - `ProxyBridge_CLI.exe`
   - `ProxyBridgeCore.dll`
   - `WinDivert.dll`
   - `WinDivert64.sys`
3. 以**管理员身份**运行 `build/bin/ProcCage.exe`（manifest 已设 `requireAdministrator`；WinDivert 驱动需要管理员）。
4. 确认 Clash 已开、节点已选、**系统代理和 TUN 都关闭**（只开本地 SOCKS5 端口，默认 7890）。

> 若杀软报 WinDivert 为 HackTool，需加白名单，否则引擎起不来。

## 使用

- 托盘图标单击 → 显示窗口；点窗口 X → 隐藏到托盘；设置页"退出"才真正退出。
- 主界面状态灯：绿色=正常代理，红色=已熔断（Clash 离线），橙色=IP 漂移告警。
- 应用开关：开启则该应用 TCP 走代理、UDP/IPv6 按设置阻断；关闭则完全直连，不影响其他程序。
- `+ 添加应用`：选 `.exe`，默认扫描同目录子进程（排除 node/python/git 等通用进程），合并进同一条规则。
- 设置页：改 Clash 端口、重锁/解锁出口 IP、协议清洗开关、查看引擎存活、打开配置目录。

## PoC 验收（必须按顺序做）

### 1. 正常通
开 Clash（关系统代理与 TUN）→ 开 ProcCage → 启动 Antigravity 或在受管应用里 curl → 出口 IP = 节点 IP；同时普通浏览器/微信仍是本地 IP。

### 2. 熔断稳
保持 Kill Switch 开启，直接退出 Clash → 2 秒内状态条变红显示"Clash 未运行"，受管应用请求失败（确认没有回退本地直连）。

### 3. 恢复快
重新打开 Clash → 2 秒内自动恢复绿灯，受管应用恢复联网。

### 4. 引擎异常兜底（针对"引擎死了=全量直连"缺口）
在受管应用持续请求时，任务管理器强杀 `ProxyBridge_CLI.exe` → ProcCage 应立即为受管应用写 Windows 防火墙出站 BLOCK 规则，请求失败；重启引擎验证出口后规则删除、联网恢复。

> 这 4 项没跑过之前，不能说"0 泄露"，只能说"规则已配置，未验证"。

## 已知边界（v1 不做）

- **先开连接器、再开目标软件**：WinDivert 无法接管启动前已建立的旧 TCP 长连接。
- **不解密加密 DoH**：包层看不到域名内容；靠 TCP 全进代理 + UDP 全封保证出口不跑本地宽带。
- **不做 ETW 进程树追踪**：用同目录 `.exe` 静态扫描代替；装在别处且非同目录的子进程可能漏网。
- **不做 WFP 原生过滤器**：兜底用 Windows 防火墙规则（按 AppID 限定，条件触发）。
- 检测到系统代理或 TUN 开启只做界面提示，不自动关闭。

## 未验证项（需 PoC 确认）

1. 多进程分号拼接在 `.pbprofile` 的 `ProcessName` 字段是否对 CLI 生效（文档只在 GUI 章节写明）。
2. `LocalhostViaProxy` 字段大小写（文档 schema 为 `LocalhostViaProxy`）。
3. WinDivert 驱动反复加载的竞态：连续切换 online/offline 10 次是否出现 `ERROR_HOST_UNREACHABLE`。
4. 出口探测服务（ipinfo.io / 1.1.1.1）在当前节点下是否可达。

## 开发

需要 Windows、Go 1.23 或更新版本、Node.js 22、WebView2 和 Wails CLI 2.12。源码仓库不包含生成的前端资源或第三方引擎；全新检出后先构建前端，再编译 Go：

```powershell
cd frontend
npm ci
npm run build
cd ..
go test ./...
go build ./...

# 开发模式（热重载）
wails dev

# 生产构建
wails build
```

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。ProxyBridge 及 WinDivert 是独立第三方项目，使用和分发时请分别遵守其许可证；本仓库不包含其二进制文件。

## 当前实现与验证边界

规则切换前会尝试为已启用应用及扫描到的辅助程序安装防火墙阻断，切换完成后在正常态移除阻断。引擎异常退出时也会尝试阻断。启动项通过任务计划程序以最高权限运行 `--silent`。

本项目尚未在真实 ProxyBridge、Clash 和管理员权限环境下完成端到端验证。引擎进程存活不代表驱动已成功接管流量；引擎异常退出至防火墙规则生效之间仍有时间窗口。出口探测存在网络超时，不能保证两秒内完成所有状态切换。请勿将当前版本作为无泄漏保证，需先完成上面的 PoC。
