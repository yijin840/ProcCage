# ProcCage

> 当前轻量版仍在验收：以下历史说明中关于防火墙、Hook、Clash 扩展脚本、强制管理员权限及退出门禁的描述属于旧方案，不代表当前运行路径。当前版本通过独立 Mihomo 和应用启动代理参数接入，不写持久化阻断规则。应用兼容性及运行期间故障行为须逐项实测，不能视为全流量透明接管。
>
> 网络验证使用进程和连接采样，只反映采样期间观测到的行为；瞬时短连接、UDP、DNS 或未覆盖的辅助进程可能未被记录，因此采样不能证明绝对没有回退或泄漏。

ProcCage 是一个面向 Windows 的轻量级中文托盘工具，让选定的应用通过**独立于你日常使用的** Clash/Mihomo 通道连接，其他应用保持原有网络路径。它使用 Go 和 Wails 构建界面，通过注入自研 Hook DLL 在进程内改写连接目标，配合常驻防火墙阻断实现故障关闭。

> **当前状态：V1.0 开发中，尚未完成完整防泄漏验收。**
> 经 ProcCage 托管的进程在上游断开时会被拒绝而非回退直连，这一点已用受控实验验证；但防火墙规则的真实写入、TUN 冲突下的端到端阻断、节点切换后的出口变化、Codex 桌面版适配等均**尚未验证**。**不要依赖本项目保护敏感流量**，也不要把界面状态或单次 IP 查询视作安全保证。完整清单见 [SECURITY.md](SECURITY.md)。

## 这个工具解决什么问题

**它做的**：让经 ProcCage 启动的应用走**专用**代理通道，其他应用不动。用于日常分流，例如让 Antigravity 走某个节点出口，同时浏览器、通讯软件保持本地网络。

**它保证的**（以管理员实机验收为准，见 SECURITY.md）：

- 应用以**普通用户中等完整性**启动，不继承 ProcCage 的管理员权限；最小权限启动失败则拒绝启动，绝不退回管理员运行。

- 专用通道不可用时**拒绝提供保护**，绝不回退到你的日常端口（7897/7890）。回退会让流量跑到"专用节点选择"不起作用的通道上，看起来正常、实际隔离已失效。
- 受管进程的连接会先被 Hook 改写到本机中继，中继再连专用上游。上游不可用时连接直接失败，不会回退直连。
- 启动前由**同一套门禁**统一判定（配置完整 → 无 TUN/系统代理冲突 → 专用通道与节点有效 → 专用端口路由可证 → 防火墙规则经 ActiveStore 与路径核验真实生效 → 出口满足锁定 → Hook 注入成功），任一项无法确认即拒绝，不存在部分条件放行。

**它不保证的**：未经 ProcCage 启动的进程、32 位程序、不经过 Winsock 的流量、走共享解释器（node/git/python）的流量。详见 [SECURITY.md](SECURITY.md)。

## 为什么这样可以做到故障关闭

早期版本依赖 ProxyBridge 的 WinDivert 包层改写，而 Windows 防火墙出站规则位于 WFP `ALE_AUTH_CONNECT` 层（连接授权），**授权层先于包层生效**，导致"常驻阻断"与"正常转发"互斥——引擎一崩就漏。

改用进程内 Hook 后这个矛盾消失：Hook 在应用调用 `ConnectEx` 时就把目标地址改写为 `127.0.0.1`，数据包到达 WFP 时目标已经是回环地址，常驻阻断不再干扰正常转发；而阻断依然挡住该进程的其余出站。两层互补，故障时由阻断兜底。

**代价**：Hook 必须在进程启动时注入，所以受管应用需要从 ProcCage 启动，不能先开程序再拨开关。

## 核心设计：专用通道，零回退

```text
ProcCage 托管启动
  └─ CreateProcess(SUSPENDED) → 注入 hook64.dll → 校验 → Resume
        ↓
受管应用 → Hook 改写目标为 127.0.0.1:<中继端口> → 自研中继 → 127.0.0.1:7898（专用）→ ProcCage-Node 组
        ↓
Windows 防火墙常驻阻断该应用的其他出站（loopback 不受影响）
```

**专用通道从哪来**：由 Clash Verge 的**全局扩展脚本**在你的配置里追加一个 `ProcCage-Node` 组和一个 `127.0.0.1:7898` 的 socks 入口。ProcCage 只读写这一个组，你原有的策略组、节点选择、7897 端口一概不动，也不会改写订阅 YAML。配置方法见 [Clash Verge 扩展脚本文档](docs/CLASH_VERGE_EXTENSION.md)。

**零回退规则**：独立模式下，如果 `7898` 不可用，ProcCage 判定为"专用入口未建立"并拒绝保护，**不会**改用你的 7897。首次启动、运行中、配置重载后都保持这个约束。

**端口身份**：专用端口与 Clash 的 `mixed-port` / `port` / `socks-port` / 主端口重合时一律拒绝——共用端口意味着该端口的路由在开启时就已确定，`ProcCage-Node` 组对它没有作用。

**路由验证**：仅"端口可连 + 组存在 + 出口查询成功"不算成立。优先用控制接口 `/configs` 确认该端口确实是本脚本建立的 listener；取不到时退而用 `/connections` 的 `chains` 确认流量确实经由 `ProcCage-Node`。两者都无法确认时，界面显示"无法确认专用端口路由"并拒绝放行。

## 首次使用会遇到的五种状态

ProcCage 明确区分五种"未就绪"，每种给出不同的下一步，**只有真正缺脚本时才提示复制脚本**：

| 状态 | 含义 | 你需要做什么 |
| --- | --- | --- |
| `Clash 未运行` | 本机 Clash 端口无响应 | 启动 Clash Verge（ProcCage 不会替你启动或修改它） |
| `专用入口未建立` | Clash 在跑，但没有 7898 入口 | 启用扩展脚本（这是唯一会提示复制脚本的状态） |
| `未选择节点` | 入口已就绪，组内未选节点 | 到节点列表选一个并点"应用节点" |
| `配置错误` | 组缺失、非可选组或没有成员 | 检查扩展脚本是否已正确合并并刷新 |
| `验证失败` | 入口与节点就绪，但出口验证未通过 | 查看错误详情；期间保持阻断 |

**两个问题同时出现时**：首页按优先级排序呈现，主标题是排第一的那条，其余以次级行列出。例如同时开着 TUN 且未建 7898 时，标题是「环境冲突 · 已阻断」，下方另列一条「专用入口未建立」——不会出现标题说冲突、正文说没有入口的自相矛盾。

## 冲突处理：TUN 与系统代理

检测到 TUN 或系统代理开启时，ProcCage **不会替你关闭**，而是：

1. 拒绝启动新的受管应用；
2. 暂停现有受管通道并断开在途连接；
3. 上报"环境冲突 · 已阻断"——这是**主动阻断**，不是故障；
4. 暂停期间保留原节点名与上次出口信息，不会显示成"节点已删除"；
5. 你关闭冲突项后，重新验证通过才恢复放行。

## 应用四态

列表里每个应用只会处于以下四态之一，副文案直接来自后端实时检查，不是静态图标：

| 状态 | 含义 | 主按钮 |
| --- | --- | --- |
| `未运行` | 没有任何相关进程 | 启动 |
| `运行中 · 已隔离` | 由 ProcCage 启动，Hook 与规则均已生效 | 重启隔离 |
| `运行中 · 未受管` | 你自己先打开的实例，没有 Hook | 重启隔离 |
| `运行中 · 已阻断` | 进程在跑，但通道暂停/冲突/离线 | 重启隔离 |

**"未受管"是刻意暴露的状态**：一个没被注入的进程只能被防火墙挡住，而不是被代理。界面不会把它说成"已隔离"。对未受管实例点"重启隔离"时，ProcCage 会先提示你保存工作，**不会直接强杀**；若该实例尚未关闭，启动会被拒绝并说明原因。

## 旧配置迁移

早期版本把 Codex 拆成「Codex 桌面」和「Codex 服务」两行，且指向已失效的 WindowsApps 路径。启动时会自动合并为单个「Codex」：

- 只匹配**这个预设的完整签名**（名称 + WindowsApps/openai.codex_ 路径），你自己添加的应用即使也叫 Codex 也不受影响；
- 能找到可执行文件时保持原启用状态并指向它；找不到时保留该行但停用，并提示重新选择 （不会静默删除）；
- 迁移结果以中性提示条展示一次，不写入错误条。

## 安全退出与残留清理

- **退出**：存在受管应用时 ProcCage **拒绝退出**并说明原因。确认后它会先请求各应用正常关闭，再核对系统进程表；只要受管可执行文件（含其专属关联进程）仍存活，就**继续运行并保留规则**，不会带着一个已失去保护的进程退出。托盘菜单的「退出」走同一条路径。
- **停止 / 移除**：只发送正常关闭请求，**从不强杀**。应用未退出（例如停在保存确认框）时，操作会被拒绝并说明原因，由你自己保存后关闭。
- **清理系统残留**：先检查受管进程**并结合系统进程表**核对已配置路径，再列出将要删除的资源，需二次确认。遇到以下任一情况一律**拒绝清理**：受管进程存活、配置损坏或缺失、配置为空但仍有 ProcCage 规则、规则与当前配置不一致。只删除带 `ProcCage-managed` 归属标记的规则与 `ProcCage` 开机任务。
- **独立恢复脚本**：主程序打不开时，用发行目录里的 `recover-proccage.cmd`（双击，自动请求管理员权限）或 `recover-proccage.ps1`。它支持 `-WhatIf` 预览（绝不做任何修改），清理动作全部包在 `ShouldProcess` 内；`-Yes` 只跳过交互确认，**不能绕过安全检查**。检测到受管进程存活或配置损坏时直接拒绝，退出码 3。

```powershell
# 只预览，不删除
powershell -ExecutionPolicy Bypass -File .\recover-proccage.ps1 -WhatIf
```

## 运行环境

- Windows 10/11，x64；需要 WebView2 运行时。
- 本机已安装并启动 Clash Verge，且已按文档启用扩展脚本（建立 `ProcCage-Node` 组与 7898 入口）。
- **管理员权限**：注入需要创建远程线程，常驻阻断需要写防火墙规则（`ProcCage.exe` 的 manifest 已声明 `requireAdministrator`）。
- 32 位程序不支持：检测到 32 位子进程会直接终止并报错，不会无保护放行。

## 从源码构建

依赖：Windows、Go 1.23+、Node.js 22、WebView2、Wails CLI 2.12、64 位 MinGW-w64 gcc（编译 Hook DLL）。

```powershell
# 1. 前端
cd frontend
npm ci
npm run build
cd ..

# 2. 编译 hook64.dll（产物到 build/bin/bin）
.\native\build-hook.ps1 -CC "C:\msys64\mingw64\bin\gcc.exe"

# 3. 把恢复脚本复制到发行目录（build/bin 被 .gitignore 排除且会被 wails 清空）
.\scripts\stage-recovery.ps1 -OutDir "build/bin"

# 4. 校验
go vet $(go list ./... | grep -v 'tools/poc')
go test -race -timeout 30s ./...

# 5. 打包。wails build 会清空 build/bin，因此打包后要重跑第 2、3 步
wails build
.\native\build-hook.ps1 -CC "C:\msys64\mingw64\bin\gcc.exe"
.\scripts\stage-recovery.ps1 -OutDir "build/bin"
```

产物齐全时 `build/bin/` 下应有：

```text
build/bin/ProcCage.exe
build/bin/bin/hook64.dll
build/bin/recover-proccage.cmd
build/bin/recover-proccage.ps1
```

缺少 `hook64.dll` 时受管启动会被拒绝（fail-closed），不会让应用在无保护状态下运行。

**注意**：`native\build-hook.ps1` 需要 MinGW 的 `bin` 在 `PATH` 中（子进程 `cc1` 依赖其中的 DLL）。若报 `gcc failed with exit code 1` 却无输出，先补 PATH：

```powershell
$env:PATH = "C:\msys64\mingw64\bin;$env:PATH"
```

## 可复现实测

### 阶段 4 命令行验证

`tools/poc/stage4verify` 直接调用产品包，在你自己的机器上复现四项结论：

```bash
go run ./tools/poc/stage4verify
```

它检查：专用端口不可用时是否回退主端口、TUN/系统代理冲突检测、上游不可用时的闭锁行为、五态互斥。每项打印 PASS/FAIL 与背后的具体观测值。

本机实测输出（2026-12-05，Windows 10.0.26300）：

```text
user mixed port 7897 alive=true
dedicated port  7898 alive=false (refused)
channelTarget decision = 0
PASS: 专用入口缺失时判定为 0（拒绝保护），未回退到 7897

TunOn()=true SystemProxyOn()=false conflict=true (TUN 模式已开启)
PASS: 冲突检测返回真实后端状态，未做自动关闭

stats accepted=1 proxied=0 upstreamFail=1 noMapping=0
PASS: 上游不可用时连接被拒绝，proxied=0，未回退直连
```

### 阶段 1 真实应用注入

`tools/poc/winhook/stage1verify` 用生产注入器启动真实应用并统计进程树与中继计数（需要一个受控上游，见 `tools/poc/winhook/upstream`）。Antigravity 2.37.0 实测结果：8 个进程全部注入成功、0 次拒绝；上游收到 `CONNECT oauth2.googleapis.com:443 (atyp=0x03)`，即域名而非 IP，本地无 DNS 泄露；断流时 `accepted=15 proxied=0 upstreamFail=15`，无回退。完整数据见 [SECURITY.md](SECURITY.md)。

### 单元测试

`go test ./...` 覆盖配置归一化、五态判定、零回退契约、共享工具排除、中继暂停断连、SOCKS5 握手、规则命令构造等。可选的出口查询测试需要已有 SOCKS5 服务：

```bash
PROCCAGE_TEST_SOCKS_PORT=7897 go test -count=1 -run TestLiveProxyEgress -v ./internal/control
```

真实验收应在可恢复环境中，用不同名称的受管与对照程序，以及能检查来源 IP 的服务端，分别记录正常分流、Clash 断开与恢复、出口漂移、引擎崩溃、子进程、DNS、UDP、IPv6、退出与防火墙清理。**不能用"客户端请求失败"单独证明服务端没有收到直连请求。**

## 已知限制

完整清单与未验证项见 [SECURITY.md](SECURITY.md)，要点：

- **防火墙规则尚未真机验证。** 本轮开发会话无管理员权限，规则相关逻辑仅经单元测试验证命令构造。
- **TUN 冲突下的端到端阻断未验证。** 检测与状态判定已验证，流量级效果未测。
- **Codex 桌面版未验证。** 本机未安装。
- **`proxy-providers` 兼容性未验证。** 带该段的订阅能否生成组成员**未经实测**，界面与文档不得声称已支持。
- **节点切换的出口变化未验证。** 当前专用端口未建立，无法执行。
- **Chromium 沙盒结论仅限 Antigravity 2.37.0 与本机环境。** 不外推至其他 Chromium 应用或其他版本。
- **32 位程序不支持**，检测后直接终止。
- **共享工具进程没有防火墙兜底**（`node.exe`/`git.exe`/`python.exe`/`cmd.exe`/`powershell.exe`/`pwsh.exe`/`conhost.exe` 等）。按名建规则会波及无关软件，因此严格排除；代价是纯走这些解释器的网络行为在注入失败时只会失去代理，不会被阻断。
- **`dnsapi.dll` 未常驻时 `DnsQuery` 钩子不生效。** 实测 8 个进程均如此；当前靠 `GetAddrInfoW` + 本地 DNS 合成器实现零本地解析，`DnsQuery` 是已知空档。
- **子进程覆盖依赖 `CreateProcessW`。** 通过 `ShellExecuteEx`、`CreateProcessAsUserW` 或服务拉起的进程可能漏掉。

## 配置与隐私

配置保存在 `ProcCage.exe` 所在目录的 `data/config.json`，可能含本机应用路径、控制接口地址与锁定的出口 IP，不应公开提交或随意分享。控制接口 secret 只存于本地且从不下发到界面。

出口信息查询会通过**专用通道**请求第三方服务（IPinfo、Cloudflare、ifconfig.me 或 icanhazip.com）；对应服务能看到代理出口地址。查询结果为外部服务估计，不代表安全等级、IP 纯净度或账户可用性。基础 IP 元数据查询失败与出口通道验证失败是两件不同的事，界面分别标注；查询失败时区分"未知（从未成功）"与"过期（沿用上次）"。

## 目录结构

```text
├── app.go                 状态机、五态契约、启动门禁
├── api.go                 应用/节点/设置/退出等前端接口
├── main.go                Wails 入口（无 AlwaysOnTop）
├── frontend/              中文界面（深色紧凑，单一滚动区）
├── internal/channel/      五态判定与冲突描述（纯函数，可单测）
├── internal/config/       配置持久化与强制开关归一化
├── internal/control/      端口探活、TUN/系统代理、出口查询
├── internal/discovery/    常见目标应用发现
├── internal/engine/       目录扫描与保护路径边界（共享工具排除）
├── internal/relay/        本地中继、DNS 合成、暂停/断连
├── internal/launcher/     挂起注入启动器
├── internal/icons/        ExtractIconEx + GDI 真实图标提取
├── internal/fallback/     防火墙常驻规则与生效校验
├── internal/tray/         原生 Windows 托盘（三项菜单）
├── internal/winexec/      后台系统命令
├── native/                Hook DLL 源码与 MinHook
├── scripts/               独立恢复脚本源（构建时复制到发行目录）
├── tools/poc/             独立测试辅助程序（不随发布分发）
└── build/                 图标、构建资源与独立恢复脚本
```

## 参与贡献

欢迎报告缺陷、完善中文文案和提供可复现测试。请先阅读 [CONTRIBUTING.md](CONTRIBUTING.md)，涉及安全的问题请按 [SECURITY.md](SECURITY.md) 处理。

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。MinHook、Wails 和其他第三方组件有各自的许可证与分发要求；使用或分发它们时请分别查阅其上游说明。
