# Stage B 记录：引擎替换

日期：2026-12-04
前置：Stage A 完成（commit f4ade85），防火墙共存验证通过（CASE 1/2 均 PASS，确认 AppID Block 不拦 loopback）。

## 架构变化

移除 ProxyBridge / WinDivert 外部引擎，改为进程内中继 + 注入启动器。

```
ProcCage.exe
├─ internal/relay        进程内中继，创建共享内存，监听回环端口
├─ internal/launcher     CREATE_SUSPENDED + 注入 hook64.dll + 校验 + Resume
├─ internal/fallback     常驻出站阻断（ProcCage-Guard- 前缀）
└─ internal/engine       仅保留目录扫描（ProxyBridge 托管与 pbprofile 已删除）
```

中继做成进程内组件而非子进程：单文件分发，生命周期与托盘应用天然绑定，退出即失效（fail-closed）。

## 关键设计决策

1. **共享内存由 ProcCage 创建**，Hook 通过 `OpenFileMapping` 打开。中继在 `relay.Start` 里创建并写入端口与开关，最后才置 `relayReady=1`——Hook 在此之前不会改写任何连接。
2. **常驻阻断不再按模式切换**。Hook 在用户态把目标改为回环，WFP 看到的是 127.0.0.1，所以阻断可以常驻而不会拦截正常转发。原 `blockedMode` 条件逻辑已删除。
3. **回环"排除"不是靠 Allow 规则**。Windows 防火墙中显式 Block 优先于 Allow，`-RemoteAddress` 也不支持排除语法。实际机制是 AppID Block 不作用于 loopback，这一点由 verify-firewall.ps1 CASE 1 实测确认，代码注释里写明了依赖关系。

## 遇到的问题与修复

**1. `GetExitCodeThread` 无法校验 64 位注入结果。**
它只返回 32 位退出码，而 64 位 HMODULE 是 64 位地址，低 32 位可能恰好为 0，导致成功注入被判为失败。
改为 `Toolhelp32Snapshot` 枚举目标进程模块，按其是否包含 `hook64.dll` 判定。失败时把已加载模块列表带进错误信息，便于排查。

**2. 相对路径导致 LoadLibraryA 返回空。**
测试程序在 `bin/` 下运行，用相对路径拼出的 DLL 路径不存在。launcher 增加了启动前的存在性校验，测试程序改为从 `go.mod` 向上定位项目根。

**3. `go vet` 对共享内存映射报警。**
`MapViewOfFile` 返回 `uintptr`，直接转 `unsafe.Pointer` 触发 unsafeptr 检查。改为位模式复制（取地址再解引用），语义等价且不涉及 GC 堆，vet 通过。

## 测试结果

### 单元测试（`go test ./...` 全绿）

| 包 | 覆盖内容 |
|---|---|
| internal/relay | 共享内存布局断言（sizeof 与 6 个字段偏移，对照 C 结构实测值）、Fake-IP 稳定性与环形淘汰、DNS 合成（A/AAAA/畸形包/截断问题） |
| internal/fallback | 规则命名、出站阻断参数、幂等、空路径跳过、失败透传、prune 覆盖双前缀、并发下单次 add、调用日志上限 |
| internal/engine | 目录扫描、主程序优先、通用进程名排除 |
| 根包 | 状态机判定 7 例、启动拒绝（无 DLL / 未知应用） |

`go vet`（排除 tools/poc 的 Win32 指针转换）通过。

### 端到端（`tools/poc/winhook/e2e`，驱动主线包）

| 场景 | 结果 |
|---|---|
| 上游正常 | `accepted=1 proxied=1`，上游收到 `CONNECT example.com:80 (atyp=0x03)`，测试程序拿到 marker → **PASS** |
| 上游关闭（模拟 Clash 断线） | `accepted=1 proxied=0 upstreamFail=1`，程序报错且连接只到 `127.0.0.1:<relay>` → **FAIL-CLOSED** |

### 构建

`native/build-hook.ps1` 从源码编译 `hook64.dll` 到 `build/bin/bin/`。本地验证 `wails build` + DLL 放置后产物齐全（`ProcCage.exe` + `bin/hook64.dll`）。

CI 增加：MSYS2 提供 gcc、`go vet`、DLL 编译、产物存在性校验、artifact 上传。

## 未验证 / 后续

- **GUI 交互未实测**：LaunchApp 已接入后端，前端尚未加启动入口（Stage C 处理）。
- **32 位目标拒绝**逻辑已实现（`IsWow64Process2`），但本机无 32 位测试程序，未实测。
- **Chromium 双保险**（`--proxy-server` 等启动参数）未实现，Stage C/D 处理。
- 常驻防火墙与 Hook 的**主程序级**联调（ProcCage 以管理员运行并托管真实应用）未做，需要提权环境。
