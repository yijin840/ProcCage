# 安全说明与已知边界

ProcCage 尚未完成完整的防泄漏验收，**不应作为敏感流量的唯一保护手段**。本文件如实记录已验证范围、未覆盖范围与设计边界，避免把有限测试当作安全证明。

## 一、当前架构的安全主张

ProcCage 只做三件事，且不做第四件：

1. **注入**：通过 `CreateProcessW` 挂起创建 + `LoadLibraryA` 远程线程，把 `hook64.dll` 载入受管进程；确认模块加载成功后才恢复进程。失败即终止目标进程（fail-closed）。
2. **重定向**：在目标进程内 inline hook `WSAIoctl`（替换 ConnectEx 指针）、`connect`、`GetAddrInfoW`、`sendto`、`WSASendTo`，把非回环 IPv4 连接改写到 `127.0.0.1:<relay>`，并把原始目的地址写入共享内存表。
3. **转发**：中继按源端口从共享表恢复真实目的，以 SOCKS5 连到**专用**上游端口转发。

不做：WFP 内核驱动、多隔离环境、第三方 IP 风控、自动选点/轮换、安装包、改写用户订阅 YAML 或系统代理/TUN。

## 二、已验证范围（2026-12-05）

### 2.1 真实应用注入 —— Antigravity（阶段 1）

实测环境：Windows 10.0.26300，Antigravity 2.37.0（自动更新已下载 2.38.0 但未切换；**结论仅限 2.37.0 与本机环境，不外推至其他 Chromium/Electron 应用或版本**）。

| 观察项 | 结果 |
| --- | --- |
| 主进程注入 | 成功，6 个 hook 全部安装（`installed=6`） |
| 子进程继承 | 8 个进程全部 attach，`inject: verified hook64.dll` 全部通过，**0 次拒绝** |
| Chromium 沙盒是否拒载 DLL | **未发生**。渲染/GPU/工具进程均成功加载 |
| 流量走向 | 上游收到 `CONNECT oauth2.googleapis.com:443 (atyp=0x03)`，即域名而非 IP，本地无 DNS 泄露 |
| 中继计数（上游可用） | `accepted=13 proxied=13 upstreamFail=0` |
| 中继计数（上游断） | `accepted=15 proxied=0 upstreamFail=15`，无一条回退直连 |
| 旁路影响 | 同期非受管 `curl` 正常，用户 Clash 进程与 7897 端口未被触碰 |

**关于沙盒的谨慎表述**：Chromium 子进程默认以受限令牌运行，理论上可能拒绝加载任意 DLL。本次实测中该应用未启用会阻止此路径的沙盒级别，因此注入成功。**这不能推断所有 Chromium 应用都可行**；对启用严格沙盒的浏览器，注入可能失败，此时产品行为是终止该子进程（fail-closed），而不是放行。

### 2.2 通道与闭锁 —— 命令行验证（阶段 4）

| 验证项 | 命令/依据 | 结果 |
| --- | --- | --- |
| 专用端口缺失不回退主端口 | `go run ./tools/poc/stage4verify` 第 1 项 | 7897 存活、7898 拒绝，判定 `channelTarget=0`，**未回退** |
| TUN/系统代理冲突检测 | 同上第 2 项 | 实测 `TunOn()=true`、`SystemProxyOn()=false`，判定为冲突，**未自动关闭** |
| 上游不可用时闭锁 | 同上第 3 项 | `proxied=0 upstreamFail=1`，客户端连接被强制关闭，无直连 |
| 五态互斥 | 同上第 4 项 + `internal/channel` 单测 | 仅 `ready` 为可用；未选节点时 `needsScript=false` |

### 2.3 P0 整改后的门禁与生命周期（代码级）

| 项 | 状态 | 依据 |
| --- | --- | --- |
| 先判定后放行、单一放行决策 | 代码实现完成 + 自动化测试通过 | reconcile 顺序 + TestUnverifiableFirewallKeepsTheGateShut |
| 健康刷新不断连 | 代码实现完成 + 自动化测试通过 | gateOpen 仅在变化时动作 + TestReconcileDoesNotFlapTheGateWhenStateIsStable |
| 防火墙 ActiveStore / 路径 / profile 三重核验 | 代码实现完成 + 自动化测试通过（命令构造） | verifyScript + 三条 probe 测试 |
| 无法确认时报异常而非"已阻断" | 代码实现完成 + 自动化测试通过 | decideGuardState + TestFirewallCannotVerifyIsGuardErrorNotBlocking |
| 节点切换：暂停→切换→回读→验出口→固化→恢复 | 代码实现完成（端到端待实机） | ApplyNode |
| 专用端口不得与普通代理端口重合 | 代码实现完成 | channelTarget / nodePortConflict + ReservedPorts |
| 路由证据（listener / chains） | 代码实现完成（需真实 Clash 验证） | VerifyDedicatedRouting |
| 停止 / 移除不强杀 | 代码实现完成 | RequestGracefulStop + StopApp / RemoveApp |
| 退出不可绕过进程存活检查 | 代码实现完成 + 自动化测试通过 | ForceQuit + TestQuitRefusesWhileManagedAppIsHosted |
| 残留清理保守拒绝 | 代码实现完成 + 自动化测试通过 | InspectResiduals.Blocked + 三条拒绝测试 |
| 恢复脚本 ShouldProcess 与门禁 | 代码实现完成 + 真实环境验证通过（本地实测） | -WhatIf 前后规则数不变；损坏配置 -Yes 退出码 3 |
| 共享工具主路径与子路径均排除 | 代码实现完成 + 自动化测试通过 | GuardPaths + TestGuardPathsSkipsSharedMainExecutable |
| 配置损坏进入异常态、不删规则 | 代码实现完成 + 自动化测试通过 | TestBrokenConfigRefusesLaunchAndKeepsRules |
| 迁移继承 Processes / ScanDir、运行中延后 | 代码实现完成 + 自动化测试通过 | 两条迁移测试 |
| 中继 Pause 与连接登记同锁、Stop 等待协程 | 代码实现完成 + 自动化测试通过（-race） | 两条并发测试 |
| 最小权限启动 | 代码实现完成（**待负责人管理员实机验收**） | startAsInteractiveUser + CreateProcessWithTokenW |

### 2.4 状态契约与门禁（代码级）

| 项 | 状态 | 依据 |
| --- | --- | --- |
| 双异常分条呈现 | 代码实现完成 + 自动化测试通过 | `channel.Issues` 排序 + `TestIssuesReportConflictBeforeMissingEntry`、`TestHeadlineAgreesWithIssuesUnderDoubleFault` |
| 启动按钮硬绑定通道状态 | 代码实现完成 + 自动化测试通过 | `ChannelReady`/`LaunchBlockReason` + `TestLaunchBlockReasonTracksIssues`；前端按同一字段置灰 |
| 节点切换后状态更新 | 代码实现完成 + 自动化测试通过 | `reconcile()` 与 `refresh()` 拆分 + `TestRefreshSkipsDuringSwitchButReconcileDoesNot` |
| 退出拦截 | 代码实现完成 + 自动化测试通过 | `Quit()` 返回错误 + `TestQuitRefusesWhileManagedAppIsHosted` |
| 旧配置迁移 | 代码实现完成 + 自动化测试通过 | `config.MigrateLegacyCodex` + 6 条迁移测试（含"不触碰用户应用"） |

以上均为**代码与测试层面**，未在管理员实机环境验证规则落地效果。

### 2.5 单元与竞态

`go vet` 与 `go test -race -timeout 30s ./...` 全绿，共覆盖 11 个包。重点用例：

- `TestChannelTargetNeverFallsBackToUserPort`：零回退契约。
- `TestDecideNoNodeDoesNotAskForScript`：未选节点不得提示重装脚本。
- `TestGuardPathsExcludesSharedTools`：`node.exe`/`git.exe`/`python.exe`/`pwsh.exe` 即使位于应用目录内也不得建规则。
- `TestPausedRelayClosesNewConnections` / `TestPauseDropsEstablishedConnections`：节点切换时暂停必须真正断开。
- `TestConflictBlocksProtection`：TUN/系统代理必须判为阻断态。

## 三、未验证范围（重要）

以下均**没有**做真机验证，不得据此声称安全：

1. **防火墙规则的真实落地**。本轮会话无管理员权限（`net session` 失败），`EnsureBlocked`/`VerifyBlocked`/`CountRules` 只经单元测试用桩验证命令构造，**未在真实 Windows 防火墙写入任何规则**。生产 manifest 要求 `requireAdministrator`，实际运行时才会有权限。
2. **TUN 冲突下的端到端阻断效果**。冲突检测与状态判定已验证，但“开启 TUN 时受管应用确实拿不到网络”未做流量级验证。
3. **Codex 桌面版**。本机未安装（`LOCALAPPDATA` 下无 `openai.codex_*`），现有配置里的路径指向不存在的 `WindowsApps` 目录，因此未验证。
4. **`proxy-providers` 兼容性**。用户当前配置无 `proxy-providers` 段，扩展脚本文本按 `config.proxies` 生成成员。带 `proxy-providers` 的订阅能否正确生成组成员**未经实测**，UI 与文档不得声称已支持。
5. **节点切换的端到端出口变化**。暂停/切换/复验/恢复的代码路径与单测已覆盖，但“切换后出口 IP 真的变了、且主 Clash 节点不变”未做真机验证——当前专用端口未建立，无法执行。
6. **安全退出的拦截行为**。`Quit()` 在受管进程存活时保留规则的逻辑已实现，未在真实防火墙环境验证。
7. **32 位程序**。仅有 `hook64.dll`；32 位目标被 `IsWow64Process2` 识别后直接终止。
8. **`dnsapi.dll` 未常驻时的 `DnsQuery` 路径**。实测 8 个进程均记录 `dnsapi.dll not resident, DnsQuery hooks skipped`，该路径未生效；当前依赖 `GetAddrInfoW` + 本地 DNS 合成器，仍实现零本地解析，但 `DnsQuery` 是一个已知空档。
9. **UDP/IPv6 实际阻断效果**。开关与 hook 逻辑存在，未做流量级验证。

## 四、设计边界（不是缺陷，是刻意取舍）

- **共享工具进程不设防火墙规则**。`node.exe`、`git.exe`、`python.exe`、`cmd.exe`、`powershell.exe`、`pwsh.exe`、`conhost.exe` 等由多款软件共用，按名建出站阻断会波及无关程序。因此这些进程**没有防火墙兜底**；若某应用的网络行为完全经由共享解释器，注入失败时它不会被阻断，只会失去代理能力。这与“不误伤其他应用”是同一枚硬币的两面。
- **中继在 ProcCage 进程内**。ProcCage 退出即中继消失，受管应用 fail-closed 而非直连。代价是无法在 ProcCage 不运行时保持代理。
- **不接管系统代理与 TUN**。检测到即拒绝启动并阻断，绝不自动替用户关闭。
- **不动订阅与用户配置**。专用组与端口由 Clash Verge 全局扩展脚本建立，ProcCage 只读写 `ProcCage-Node` 一个组。

## 五、报告问题

如发现可能造成流量泄漏、越权或敏感信息暴露的问题，请优先使用本仓库 GitHub “Security” 页中可用的私密漏洞报告功能，避免先公开完整利用细节。如果仓库未开放该功能，请先提交不含敏感细节的 issue，请维护者提供私密沟通方式。

报告时请说明版本、环境、复现条件、预期与实际结果，以及可能的影响。请勿提交令牌、账号信息、真实 IP、订阅或未脱敏日志。维护者确认并修复后再协商公开细节。
