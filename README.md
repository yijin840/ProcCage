# ProcCage

ProcCage 是一个面向 Windows 的轻量级中文托盘工具，让选定的应用通过本机 Clash/Mihomo SOCKS5 端口连接，其他应用保持原有网络路径。它使用 Go 和 Wails 构建桌面界面，通过注入自研 Hook DLL 在进程内改写连接目标，配合常驻防火墙阻断实现故障关闭。

> **当前状态：开发中。**
> 经 ProcCage 托管的进程在上游断开时会被拒绝而非回退直连，这一点已用受控实验验证；但 GUI 交互、Chromium 沙箱、32 位程序等场景尚未完成验收。**不要依赖本项目保护敏感流量**，也不要把界面状态或单次 IP 查询视作安全保证。

## 这个工具解决什么问题

**它做的**：让经 ProcCage 启动的应用走指定代理端口，其他应用不动。用于日常分流，例如让 Codex、Antigravity 走节点出口，同时浏览器、通讯软件保持本地网络。

**它保证的**：托管进程的连接会先被 Hook 改写到本机中继，中继再连上游。上游不可用时连接直接失败，不会回退直连；进程只能通过中继访问外网，其直连路径被常驻防火墙阻断。

**它不保证的**：未经 ProcCage 启动的进程、32 位程序、Chromium 沙箱子进程、以及不经过 Winsock 的流量。详见「安全与已知限制」。

## 为什么这样可以做到故障关闭

早期版本依赖 ProxyBridge 的 WinDivert 包层改写，而 Windows 防火墙出站规则位于 WFP `ALE_AUTH_CONNECT` 层（连接授权），**授权层先于包层生效**，导致"常驻阻断"与"正常转发"互斥——引擎一崩就漏。

改用进程内 Hook 后这个矛盾消失：Hook 在应用调用 `ConnectEx` 时就把目标地址改写为 `127.0.0.1`，数据包到达 WFP 时目标已经是回环地址，常驻阻断不再干扰正常转发；而阻断依然挡住该进程的其余出站。两层互补，故障时由阻断兜底。

**代价**：Hook 必须在进程启动时注入，所以受管应用需要从 ProcCage 启动，不能先开程序再拨开关。

## 能力一览

- 管理需要走代理的 Windows 应用，未纳入规则的应用保持直连。
- 观察本机 SOCKS5 端口、系统代理和 TUN 状态，提示异常。
- 在代理出口发生变化时提示，并允许重新锁定出口 IP。
- 查看代理出口 IP、地区、网络归属和查询时间。信息经本机 SOCKS5 代理获取，约每五分钟更新，也可手动刷新；数据源不可用时显示未知或上次结果。
- 使用应用级开关、添加和移除应用，以及配置 UDP、IPv6 和开机启动选项。
- 在设置中只读查看 Clash Verge 的可用节点；独立节点的创建与切换尚未接入，当前流量仍使用设置的 SOCKS5 端口。

ProcCage 不提供代理节点，也不是 VPN、虚拟机或完整的应用沙箱。它不会自动安装 Clash，不修改 Clash 的节点配置；默认使用本机 SOCKS5 端口，首次创建配置时会尝试检测常见端口。

## 工作方式

```text
ProcCage 托管启动
  └─ CreateProcess(SUSPENDED) → 注入 hook64.dll → 校验 → Resume
        ↓
受管应用 → Hook 改写目标为 127.0.0.1:<中继端口> → 自研中继 → Clash SOCKS5 → 节点
        ↓
Windows 防火墙常驻阻断该应用的其他出站（loopback 不受影响）
```

两个组件：

- **hook64.dll**：注入受管进程，在用户态把 `ConnectEx` / `connect` 的目标改写成回环，DNS 返回 Fake-IP，UDP 与 IPv6 按开关丢弃。子进程通过 `CreateProcessW` 自动继承注入。
- **本地中继**：运行在 ProcCage 进程内，按源端口还原原始目标，用 SOCKS5 连上游，域名以 `ATYP=0x03` 透传由远端解析。

**为什么这样能故障关闭**：Hook 在数据包进入内核前就把目标改成了回环，所以防火墙常驻阻断看到的只是 `127.0.0.1`，不会误拦正常转发；而上游断开时中继直接关闭连接，应用拿到错误而不是回退直连。这一点已用受控实验验证（见 [Stage B 记录](docs/STAGE_B.md)），但**仅覆盖经 ProcCage 启动的进程**。

## 运行环境

- Windows 10/11，x64；需要 WebView2 运行时。
- 本机已安装并启动 Clash/Mihomo，且配置了可用的 SOCKS5 或混合端口。
- 为符合本项目的预期使用方式，关闭 Clash 的系统代理和 TUN。
- **管理员权限**：注入需要创建远程线程，常驻阻断需要写防火墙规则。
- 管理 32 位程序暂不支持：检测到 32 位子进程会直接终止。

首次创建配置时会尝试发现正在运行的 Codex 桌面进程、常见位置的 Antigravity 和常见 SOCKS5 端口。自动发现仅覆盖已识别的进程和路径；已存在配置不会被自动覆盖，也不能保证发现所有子进程。

## 准备 Hook DLL

`hook64.dll` 由仓库内的 `native/` 源码编译，随发布包分发。从源码构建：

```powershell
.\native\build-hook.ps1          # 需要 64 位 MinGW-w64 gcc
```

产物必须位于 `ProcCage.exe` 同级的 `bin` 目录：

```text
ProcCage.exe
bin/
└── hook64.dll
```

缺少该 DLL 时，托管启动会被拒绝（fail-closed），不会让应用在无保护状态下运行。

## 使用

1. 启动 Clash，确认其 SOCKS5 端口；在 Clash 中关闭系统代理和 TUN。
2. 启动 ProcCage，在设置中确认端口。若未自动发现目标应用，点击“添加应用”并选择其 `.exe`。
3. 检查应用列表与开关。目录扫描会查找部分同目录或子目录程序，它不是完整的动态进程树追踪。
4. 根据需要在设置中锁定出口 IP。出口卡片显示最近一次经代理查询到的数据，地区和运营商可能不可用；它不检测 DNS、WebRTC、IP 纯净度或账户风险。
5. 点击右上角“×”隐藏到托盘；点击主界面“退出”或设置页“退出 ProcCage”彻底退出。

**退出行为：**程序会停止由它管理的引擎并尝试清理应急防火墙规则。退出后不再提供进程代理保护，受管程序可能使用系统原有网络路径。请先关闭不应直连的应用。

## 安全与已知限制

- **保护范围限于经 ProcCage 启动的进程。** 你自己先打开的程序没有被注入，只受防火墙阻断影响：它们会被挡在代理之外，而不是被代理。
- **必须从 ProcCage 启动。** 启动前已经运行的进程没有 Hook，旧连接也不在新规则内。
- **32 位程序不支持。** 检测到 32 位子进程会终止它并报错，不会无保护放行。
- **子进程覆盖依赖 `CreateProcessW`。** 通过 `ShellExecuteEx`、`CreateProcessAsUserW` 或服务等方式拉起的进程可能漏掉。
- **Chromium 沙箱未验证。** Electron/Chromium 的 Network Service 子进程可能拒绝加载未签名 DLL，尚未实测。
- **DNS 合成是本地应答。** A 查询返回 `198.18.0.0/15` 的 Fake-IP，AAAA 与其他类型返回 NODATA。若应用自行实现 DNS 直发 UDP，仍由 `sendto` 阻断兜底。
- **回环豁免依赖系统行为。** 常驻阻断不拦 loopback 是实测结论（[Stage B 记录](docs/STAGE_B.md)），更换 Windows 大版本后需重新验证。
- **Windows 防火墙状态会被修改。** ProcCage 以 `ProcCage-Guard-` 前缀管理规则；异常退出后应检查残留规则。
- **未签名 DLL 可能被杀软拦截。** 自行编译的 hook 容易被启发式判定，需要时加入排除项。

安全问题请参阅 [SECURITY.md](SECURITY.md)。

## 配置与隐私

配置保存在 `ProcCage.exe` 所在目录的 `data/config.json`；生成的引擎规则也位于该目录。配置可能包含本机应用路径及锁定的出口 IP，不应公开提交或随意分享。运行数据、生成的规则和第三方引擎二进制已在 `.gitignore` 中排除。

出口信息查询会通过配置的本机 SOCKS5 代理请求第三方服务（IPinfo、Cloudflare、ifconfig.me 或 icanhazip.com）；对应服务可以看到代理的出口地址。查询结果为外部服务的估计，不代表安全等级或账户可用性。

## 从源码构建

依赖：Windows、Go 1.23 或更新版本、Node.js 22、WebView2 和 Wails CLI 2.12。全新检出后，先生成前端资源，再执行 Go 测试或构建：

```powershell
cd frontend
npm ci
npm run build
cd ..
go test ./...
go vet ./...
go install github.com/wailsapp/wails/v2/cmd/wails@v2.12.0
wails build
```

默认可执行文件为 `build/bin/ProcCage.exe`。引擎文件不包含在构建中，需要按前文准备。开发模式可运行 `wails dev`。首次运行会创建 `build/bin/data/`，不会自动将其提交到 Git。

## 测试与验收

`go test ./...` 覆盖配置读写、SOCKS5 握手、部分规则生成、进程发现和后台命令。可选的出口查询测试需要已有 SOCKS5 服务：

```powershell
$env:PROCCAGE_TEST_SOCKS_PORT = '7897'  # 替换为自己的端口
go test -count=1 -run TestLiveProxyEgress -v ./internal/control
Remove-Item Env:PROCCAGE_TEST_SOCKS_PORT
```

真实验收应在可恢复的独立测试环境中，使用不同名称的受管与对照测试程序，以及可检查来源 IP 的测试服务。分别记录正常分流、Clash 断开与恢复、出口漂移、引擎崩溃、目标子进程、DNS、UDP、IPv6、应用退出和防火墙清理结果。不能用“客户端请求失败”单独证明服务端没有收到直连请求。

仓库中的 `tools/poc` 是用于手工实验的测试辅助程序，不会随应用发布。现阶段测试不覆盖真实故障下的零泄漏，发布前必须补齐。已执行的隔离实验和发现见 [网络验证记录](docs/TEST_RESULTS.md)。

## 目录结构

```text
├── app.go                 应用状态和前后端接口
├── main.go                Wails 入口
├── frontend/              中文界面和 Wails 绑定
├── internal/config/       配置持久化
├── internal/control/      端口、系统状态和出口查询
├── internal/discovery/    常见目标应用发现
├── internal/relay/        本地中继与 DNS 合成
├── internal/launcher/     挂起注入启动器
├── internal/engine/       目录扫描
├── native/                Hook DLL 源码与 MinHook
├── internal/fallback/     防火墙应急规则
├── internal/tray/         Windows 托盘
├── internal/winexec/      后台系统命令
├── tools/poc/             独立测试辅助程序
├── build/                 窗口图标、构建和安装资源
└── .github/workflows/     Windows 自动构建和测试
```

## 参与贡献

欢迎报告缺陷、完善中文文案和提供可复现测试。请先阅读 [CONTRIBUTING.md](CONTRIBUTING.md)，涉及安全的问题请按 [SECURITY.md](SECURITY.md) 处理。

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。MinHook、Wails 和其他第三方组件有各自的许可证与分发要求；使用或分发它们时请分别查阅其上游说明。
