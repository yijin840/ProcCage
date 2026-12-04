# ProcCage

ProcCage 是一个面向 Windows 的轻量级中文托盘工具，让选定的应用通过本机 Clash/Mihomo SOCKS5 端口连接，其他应用保持原有网络路径。它使用 Go 和 Wails 构建桌面界面，并调用 ProxyBridge 引擎处理进程级转发。

> **当前状态：进程级分流工具，不是安全隔离产品。**
> 引擎崩溃、程序退出、Clash 断线等故障场景下，受管应用仍可能回退到本地直连；这不是理论风险，而是已实测复现的结果（见 [网络验证记录](docs/TEST_RESULTS.md)）。请勿依赖本项目保护敏感流量，也不要将引擎运行、界面绿灯或单次 IP 查询视作安全保证。

## 这个工具解决什么问题

**它做的**：让指定应用走指定代理端口，其他应用不动。用于日常分流，例如让 Codex、Antigravity 走节点出口，同时浏览器、通讯软件保持本地网络。

**它不做的**：在故障时保证不泄漏。原因是在当前架构约束下做不到——详见下文「为什么不能保证故障关闭」。

## 为什么不能保证故障关闭

Windows 防火墙出站规则位于 WFP `ALE_AUTH_CONNECT` 层（连接授权），而 ProxyBridge 的 WinDivert 工作在包层，**授权层先于包层生效**。这带来一个无法回避的取舍：

- 想要引擎崩溃时不泄漏 → 防火墙阻断必须常驻
- 但阻断常驻 → 正常代理转发一起被拦死（已实测，见测试记录）

要同时满足两者，需要 WFP `ALE_AUTH_CONNECT_REDIRECT` 重定向，而它必须编写内核 callout 驱动，与本项目「不自研 WFP 驱动」的约束冲突。

因此 ProcCage 的实际行为是：**正常态不持有任何防火墙阻断**（保证转发可用）；**故障时事后补阻断**（缩短但未消除泄漏窗口，实测为百毫秒级）。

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
受管应用 → ProxyBridge / WinDivert → Clash SOCKS5 → 代理节点
其他应用 → 不匹配 ProcCage 规则 → 系统原有网络路径
                   ↑
          ProcCage 托盘与状态监控
```

正常规则尝试让受管程序的 TCP 连接走代理，并根据设置阻断 UDP 和 IPv6。代理不可用或出口漂移时，ProcCage 尝试切换到阻断规则；引擎切换或异常退出时，也会尝试通过 Windows 防火墙阻断已知应用路径。**这不是已验证的无泄漏保证**：引擎与防火墙接管之间存在时间窗口，辅助进程覆盖及 DNS 等流量仍需验证。

## 运行环境

- Windows 10/11，x64；需要 WebView2 运行时。
- 本机已安装并启动 Clash/Mihomo，且配置了可用的 SOCKS5 或混合端口。
- 为符合本项目的预期使用方式，关闭 Clash 的系统代理和 TUN。
- ProxyBridge 4.3.0 Windows 版及其 WinDivert 依赖；加载驱动需要管理员权限。

首次创建配置时会尝试发现正在运行的 Codex 桌面进程、常见位置的 Antigravity 和常见 SOCKS5 端口。自动发现仅覆盖已识别的进程和路径；已存在配置不会被自动覆盖，也不能保证发现所有子进程。

## 准备转发引擎

本仓库不包含 ProxyBridge 或 WinDivert 的二进制文件。可从 [ProxyBridge 官方 Windows 4.3.0 发布页](https://github.com/InterceptSuite/ProxyBridge/releases/tag/v4.3.0_Windows) 获取官方安装包，并参考其说明安装到默认位置 `C:\Program Files\ProxyBridge`。

也可以从官方安装包中取得下列文件，放到 **`ProcCage.exe` 所在目录的 `bin` 子目录**，四个文件须来自兼容版本：

```text
ProcCage.exe
bin/
├── ProxyBridge_CLI.exe
├── ProxyBridgeCore.dll
├── WinDivert.dll
└── WinDivert64.sys
```

然后以管理员身份启动 `ProcCage.exe`。Windows 可能显示系统权限确认；应用本身执行后台命令时不应弹出控制台窗口。

## 使用

1. 启动 Clash，确认其 SOCKS5 端口；在 Clash 中关闭系统代理和 TUN。
2. 启动 ProcCage，在设置中确认端口。若未自动发现目标应用，点击“添加应用”并选择其 `.exe`。
3. 检查应用列表与开关。目录扫描会查找部分同目录或子目录程序，它不是完整的动态进程树追踪。
4. 根据需要在设置中锁定出口 IP。出口卡片显示最近一次经代理查询到的数据，地区和运营商可能不可用；它不检测 DNS、WebRTC、IP 纯净度或账户风险。
5. 点击右上角“×”隐藏到托盘；点击主界面“退出”或设置页“退出 ProcCage”彻底退出。

**退出行为：**程序会停止由它管理的引擎并尝试清理应急防火墙规则。退出后不再提供进程代理保护，受管程序可能使用系统原有网络路径。请先关闭不应直连的应用。

## 安全与已知限制

- **不是安全隔离产品。** 引擎退出、切换规则和后台服务故障均存在竞态；对正在运行的真实应用尚未证明故障前后没有直连。
- **故障时的泄漏窗口为百毫秒级，未消除。** 兜底逻辑在检测到引擎退出后才写防火墙规则，写规则本身需要调用系统命令。已优化为不等状态锁，但窗口仍在。
- **正常态不持有防火墙阻断。** 这是为了让转发可用；若需要常驻阻断，只能接受正常代理也被拦（见上文取舍说明）。
- **子进程覆盖不完整。** 扫描按目录和程序名进行，不自动保证覆盖安装目录外或未来启动的所有子进程；同名程序也可能受到影响。通用的 `node.exe`、`python.exe` 等默认排除。
- **旧连接不等于新连接。** 启动保护前已经建立的连接可能不按新规则处理，建议在验证保护后重新启动目标应用。
- **DNS、UDP、IPv6 未完成实测。** 阻断选项和出口 IP 卡片不是 DNS/WebRTC 泄漏测试；系统 DNS 服务和特殊协议可能不归属于目标进程。
- **IP 漂移检测有间隔。** 从出口变化到检测并应用规则之间可能有请求发出，不能承诺即时阻断。
- **网络环境可能影响判断。** 系统代理、TUN、VPN、防火墙、其他流量过滤器及杀毒软件可能改变行为或阻止引擎运行。
- **Windows 防火墙状态会被修改。** ProcCage 以 `ProcCage-Emergency-` 前缀管理应急规则；ProxyBridge 自身也可能创建入站规则。异常退出后应检查残留规则。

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
├── internal/engine/       ProxyBridge 配置与进程管理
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

本项目采用 [Apache License 2.0](LICENSE)。ProxyBridge、WinDivert、Wails 和其他第三方组件有各自的许可证与分发要求；使用或分发它们时请分别查阅其上游说明。
