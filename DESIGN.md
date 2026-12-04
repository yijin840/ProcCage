# ProcCage 设计文档（v1.0，1 小时极简托盘版）

## 1. 目标与边界

### 1.1 一句话目标
Windows 桌面托盘程序，只让指定应用（Antigravity / ChatGPT / Codex CLI / Chrome AI）的流量经 Clash 节点出口，其余程序保持本地直连；Clash 离线或出口漂移时自动熔断，防止回退本地宽带。

### 1.2 核心架构：一壳一引擎
不写任何 WinDivert / 改包代码。复用 `ProxyBridge_CLI.exe` 做无头数据面，自己只写 Go 托盘壳（控制面 + 编排 + 兜底）。

```
[ProcCage 托盘壳 Go + Wails]
  ├─ 控制面：2s 探活 Clash / 查系统代理与 TUN / 校验锁定出口 IP
  ├─ 编排层：生成 .pbprofile → 拉起/重启 ProxyBridge_CLI.exe
  └─ 兜底面：引擎非正常退出 → 写防火墙 BLOCK 规则
                    ↓
[ProxyBridge_CLI.exe]  (WinDivert 内核引擎，管理员权限)
  ├─ 正常态：目标进程 TCP:* → PROXY / UDP:* → BLOCK / IPv6 → BLOCK
  └─ 熔断态：目标进程 BOTH:* → BLOCK
                    ↓  SOCKS5
[Clash 127.0.0.1:7890] → 节点
```

### 1.3 明确不做（v1 边界）
- 不做 ETW 进程树追踪，用同目录 `.exe` 静态扫描代替
- 不做加密 DoH 解密（包层看不到）；靠 TCP 全进代理 + UDP 全封保证出口不跑本地
- 不做 WFP 原生过滤器，兜底只用 Windows 防火墙规则（按 AppID 限定）
- 不支持 Clash 系统代理 / TUN 开启场景，检测到即告警

---

## 2. 查证事实（来自 ProxyBridge 官方文档，非推测）

来源：`github.com/InterceptSuite/ProxyBridge/blob/master/Windows/README.md`（V4.0.0 CLI）。本地快照门禁不适用（外部网页），已逐条手工核对原文。

### 2.1 确实成立
| 事实 | 文档依据 |
|---|---|
| CLI 无头运行 | `ProxyBridge_CLI.exe is a lightweight native CLI that loads a .pbprofile ... runs ProxyBridge headlessly - no GUI required` |
| 参数 `--profile <path>` | 命令行选项表 |
| 动作 `PROXY` / `DIRECT` / `BLOCK` | Action 章节 |
| 协议 `TCP` / `UDP` / `BOTH` | Protocol 章节 |
| 多进程分号拼接 | `Enter multiple processes (semicolon-separated): firefox.exe; chrome.exe` |
| 默认 localhost 直连 | `LocalhostViaProxy` 默认 `false`；`127.0.0.0/8` 与 `::1` 匹配规则时直连 |
| 无代理时 PROXY 回退直连 | `Adding a rule with action PROXY while no proxy is configured will fall back to a direct connection` |
| 未匹配包放行 | `NO MATCH → Packet is re-injected unchanged (direct connection)` |
| 需管理员 | `--profile requires Administrator (WinDivert kernel driver)` |
| CLI 与 DLL 同目录 | `The CLI and ProxyBridgeCore.dll must be in the same directory` |
| 停止方式 | `Press Ctrl+C to stop ProxyBridge cleanly` |
| 许可证 | MIT |
| 上限 | ProxyConfigs ≤ 32，ProxyRules ≤ 256，TargetHosts 字段 ≤ 8191 字符 |

### 2.2 原方案描述与文档不一致 / 需修正（重要）
1. **`8191` 字符上限是 TargetHosts 字段的，不是进程名字段的。** 方案原文说"多进程分号拼接，上限 8191 字符"——文档里 8191 只写在 TargetHosts（目标主机/域名）输入框那节。进程名字段无明确上限，但目录扫描必须限制数量，按 ≤ 200 个 exe 保守处理。
2. **文档没有"热重启 <200ms"的任何依据。** CLI 只有 `--profile` + `Ctrl+C` 停止，没有 reload 参数。所以"状态一变就重写 profile 并重启引擎"的耗时是估算，未验证；且 WinDivert 驱动卸载/重载可能有竞态，重启之间需加 300ms 间隔并检测进程真正退出。
3. **`PROXY` 对某些地址强制回退 `DIRECT`**：广播、组播、`169.254.0.0/16`、DHCP 67/68、IPv6 组播/链路本地/未指定地址。文档明确 `PROXY is always overridden to DIRECT for them`，但 `BLOCK` 可显式拦截。→ 熔断态必须用 `BLOCK` 而非依赖 PROXY 失败。
4. **UDP 只有 SOCKS5 能代理**，HTTP 代理下 UDP 自动回退直连。Clash 端口必须是 SOCKS5（mixed 口通常同时支持，需实测）。→ 我们直接 `UDP:* → BLOCK`，规避这个问题。
5. **Pause 主开关会让 BLOCK 规则也失效**：`While paused, new connections go out directly: proxy rules and block rules do not apply`。CLI 是否有 pause 文档未写。→ 熔断态必须**进程级替换 profile**，不能用 pause。
6. **域名规则依赖应用自身明文 DNS**：`Domain names are learned from the application's own DNS lookups, so they only work with unencrypted DNS`。→ 我们不用域名规则，`TargetHosts: "*"`，不受影响。

### 2.3 关键缺口：引擎死亡 = 全量直连
`NO MATCH → direct` + `BLOCK 只在引擎活着时生效`。若 `ProxyBridge_CLI.exe` 被杀软干掉（WinDivert 常被判 HackTool）、崩溃、断电，所有规则消失，目标应用直连。
**决策**：`EngineManager` 监控子进程，凡非主动 `Stop()` 触发的退出，立即写 Windows 防火墙 BLOCK 规则（按 AppID 限定，仅目标应用），恢复时先起引擎验出口再删规则。这是两层不撞车的条件触发写法。

---

## 3. 数据模型

### 3.1 config.json（自己持久化）
```json
{
  "clash_port": 7890,
  "locked_ip": "",
  "locked_region": "JP 东京",
  "kill_switch": true,
  "block_udp": true,
  "block_ipv6": true,
  "silent_start": false,
  "apps": [
    { "name": "Antigravity", "exe_path": "D:\\Apps\\Antigravity\\Antigravity.exe", "enabled": true, "scan_dir": true, "processes": ["Antigravity.exe", "language_server.exe"] }
  ]
}
```

### 3.2 .pbprofile（按官方 schema 生成）
```json
{
  "Version": "1.0",
  "IsTrafficLoggingEnabled": false,
  "ProxyConfigs": [
    { "Id": 1, "Type": "socks5", "Host": "127.0.0.1", "Port": "7890", "Username": "", "Password": "" }
  ],
  "ProxyRules": [
    { "ProcessName": "Antigravity.exe;language_server.exe", "TargetHosts": "*", "TargetPorts": "*",
      "Protocol": "TCP", "Action": "PROXY", "IsEnabled": true,
      "LocalHostViaProxy": false, "ProxyConfigId": 1 },
    { "ProcessName": "Antigravity.exe;language_server.exe", "TargetHosts": "*", "TargetPorts": "*",
      "Protocol": "UDP", "Action": "BLOCK", "IsEnabled": true,
      "LocalHostViaProxy": false, "ProxyConfigId": 1 }
  ]
}
```
注意字段名大小写以官方 JSON 为准：`LocalhostViaProxy`（小写 h）——文档 schema 里写的是 `LocalhostViaProxy`，代码按这个来。

### 3.3 三态规则映射
| 状态 | ProxyRules 下发 |
|---|---|
| online | 每应用：TCP→PROXY；UDP→BLOCK（若 block_udp）；IPv6 用 `TargetHosts: "::/0"` + BOTH→BLOCK（若 block_ipv6） |
| offline（熔断） | 每启用应用：BOTH→BLOCK |
| drift（告警） | 同 offline，等用户"重锁当前 IP"或"保持熔断" |
| 应用关闭 | 不写该应用的任何规则 |

---

## 4. 状态机

```
        ┌──────────────────────────────────────────┐
        │                                          │
   [online] ──Clash探测失败且kill_switch──> [offline]
        │                                          │
        └──出口IP ≠ locked_ip──> [drift] ──────────┘
                                     │
                       重锁当前IP / 保持熔断
                                     ↓
                                  [online / offline]
```

轮询周期 2s。状态变化时：重写 profile → 停旧引擎（等 300ms）→ 起新引擎 → 更新 UI。
状态不变时不重启引擎，避免驱动反复加载。

---

## 5. 模块划分与文件结构

```
proccage/
├── DESIGN.md                 本文档
├── go.mod
├── wails.json
├── main.go                   Wails 入口 + 托盘
├── app.go                    App 结构体，绑定给前端的方法
├── internal/
│   ├── config/config.go      config.json 读写
│   ├── control/clash.go      SOCKS5 探活
│   ├── control/system.go     注册表 ProxyEnable / 网卡枚举
│   ├── control/egress.go     经代理探测出口 IP
│   ├── engine/profile.go     pbprofile 模板渲染
│   ├── engine/manager.go     CLI 进程托管 + Job Object
│   ├── engine/scan.go        目录子进程扫描
│   └── fallback/firewall.go  异常退出防火墙兜底
├── frontend/
│   ├── index.html            单页 3 视图
│   ├── style.css             320px 深色浮窗
│   ├── app.js                状态机 + Wails 绑定调用
│   └── wailsjs/              Wails 生成（自动生成，不手改）
├── bin/                      用户放置 ProxyBridge_CLI.exe + DLL + WinDivert.sys
└── README.md                 安装与 PoC 验收说明
```

---

## 6. 风险与未决项（必须在 PoC 验证）

| 项 | 风险 | 验证方法 |
|---|---|---|
| 多进程分号拼接在 profile 里是否生效 | 文档只在 GUI 章节写，CLI schema 未明确 | PoC：写两条规则的 ProcessName 分号拼接，看 Connections 日志是否两个进程都 PROXY |
| `LocalhostViaProxy` 字段名大小写 | 文档 schema 写 `LocalhostViaProxy` | PoC：profile 加载无报错，且 Clash 端口探活不被代理 |
| WinDivert 驱动反复加载 | 重启引擎可能有竞态 | PoC：连续切 10 次 online/offline，看是否 `ERROR_HOST_UNREACHABLE` |
| 目录扫描误伤通用 exe | `node.exe` / `python.exe` 被捞进规则，影响其他软件 | 代码层排除通用进程名；PoC 观察 |
| 出口探测服务的可用性 | ipinfo.io / 1.1.1.1 可能被墙或限流 | 代码层多服务 fallback（对齐 Cage 做法） |
| Clash mixed 端口是否 SOCKS5 | 若只是 HTTP，UDP 相关会回退直连 | 我们不走 UDP 代理，只 BLOCK，影响小 |
| 杀软拦截 WinDivert | 引擎起不来 | README 写清楚需加白名单 |

---

## 7. 验收标准（PoC 三项）

1. **正常通**：开 Clash（关系统代理与 TUN）→ 开 ProcCage → 启 Antigravity / curl，出口 IP = 节点 IP；浏览器/微信仍本地直连。
2. **熔断稳**：Kill Switch 开，退出 Clash → 2s 内红灯 + 目标应用请求失败（无本地直连）。
3. **恢复快**：重开 Clash → 2s 内绿灯，目标应用恢复联网。

额外第 4 项（针对缺口）：**引擎被强杀 → 防火墙 BLOCK 生效**，目标应用公网请求失败；重启引擎后规则删除、恢复联网。

---

## 8. 初始开发环境记录（不代表用户环境）
- Go 1.26.4 / Wails 2.12.0 / Node 22.23.4 / npm 10.9.9 已装
- 本机 `127.0.0.1:7890` 无监听（Clash 未运行）
- 未发现 ProxyBridge 安装
- → 骨架与代码可先写；完整 PoC 需用户装好 Clash + ProxyBridge 后执行
