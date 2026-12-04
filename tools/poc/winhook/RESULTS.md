# WinHook PoC — 实测结论

日期：2026-12-04
环境：Windows 10.0.26300，Go 1.26.4，MinGW-w64 gcc 16.2.0 (WinLibs POSIX UCRT)，MinHook（BSD-2-Clause）

**结论：自研用户态 Inline Hook 路线可行，核心风险点已用真机实测证伪。建议进入替换 `internal/engine` 的设计阶段。**

本 PoC 完全独立于 v0.2.0 主线，未修改任何现有代码，未触碰用户的 Clash、系统代理或 TUN。所有上游均为本地受控 SOCKS5 服务器。

## 1. 关键技术发现（与原始方案的差异）

| 原方案假设 | 实测结果 |
|---|---|
| Hook `ws2_32!connect` 可拦 Go | **不够。** Go 的 `net.Dial` 走 `WSASocketW` + IOCP 重叠 I/O，`ConnectEx` 才是主路径 |
| `ConnectEx` 在 DLL 导出表中 | **不是。** `ws2_32` 与 `mswsock` 都不导出 `ConnectEx`。Go 通过 `WSAIoctl(SIO_GET_EXTENSION_FUNCTION_POINTER)` + ConnectEx GUID 取函数指针后直接调用 |
| IAT Hook 可行 | **不可行。** Go 不在 PE 导入表静态导入 ws2_32 函数，而是运行时 `LoadLibrary`+`GetProcAddress` + `asmstdcall` 蹦床。必须 inline hook 导出函数体 |
| 方案描述的 Hook 清单 | **需补充 `WSAIoctl`**。这是拦住 Go 的决定性插入点 |

最终 Hook 清单：`WSAIoctl`（替换 ConnectEx 指针）、`connect`、`GetAddrInfoW`、`CreateProcessW`。

## 2. 实测项目与证据

### 2.1 正常分流 — 通过

注入 Go 测试程序后请求本地受控上游：

```
[testprog] RESULT=OK body="status=200 PROCCAGE-UPSTREAM-MARKER"
[hook] GetAddrInfoW example.com -> fake 198.18.18.1
[hook] WSAIoctl returned ConnectEx=00007FFE... substituting hook
[hook] ConnectEx s=544 localPort=3889 orig=198.18.18.1:80 -> 127.0.0.1:17799
[relay] proxied srcPort=3889 -> example.com:80 via 127.0.0.1:17788
[upstream] CONNECT example.com:80 (atyp=0x03)
```

未注入的对照程序拿到真实 `example.com` 内容，证明分流有效。上游收到的是**域名**而非 Fake-IP，说明 DNS 远端解析、本地零泄露。

### 2.2 子进程继承 — 通过

```
[testprog] child pid=32296 ppid=16776
[hook] CreateProcessW child pid=32296
[hook] attached pid=32296 relayPort=17799 relayReady=1
[hook] ConnectEx ... -> 127.0.0.1:17799   (子进程独立拦截)
```

父进程与子进程各自 attach DLL、各自装 Hook、各自被拦截。这是真·进程树继承，优于当前目录扫描方案。

### 2.3 上游断线 fail-closed — 通过

将中继上游指向一个**关闭的本地端口**（模拟 Clash 断线，未触碰真实 Clash）：

```
[testprog] RESULT=ERROR err=Get "http://example.com/": read tcp
           127.0.0.1:4876->127.0.0.1:17799: wsarecv: ... forcibly closed
[relay] upstream 127.0.0.1:17788 unreachable; closing - no direct fallback
```

程序拿到错误而非真实内容。连接目标始终是 `127.0.0.1:17799`，没有公网直连。

### 2.4 连接目标统计

连续多轮测试共记录 134 条 ConnectEx：

- 重定向到 `127.0.0.1:17799`：**130 条**
- 指向公网：**0 条**

（其余 4 条为 loopback 放行，符合设计。）

### 2.5 常驻防火墙死锁 — **未实测**

当前会话无管理员权限，无法创建 Windows 防火墙规则。`verify-firewall.ps1` 已写好，需以管理员身份运行：

```powershell
powershell -ExecutionPolicy Bypass -File tools\poc\winhook\verify-firewall.ps1
```

该脚本会：
1. 创建仅针对 `testprog.exe` 的出站 BLOCK 规则，验证正常代理不被误拦；
2. 将上游改为关闭端口，验证断线后请求失败；
3. 在 `finally` 中清除规则。

**在跑过这项之前，不能宣称"防火墙与 Hook 两层共存"已验证。** 不过从架构上看，Hook 在用户态把目标改成回环，WFP 看到的确实是 `127.0.0.1`，理论上与防火墙常驻阻断兼容。

## 3. 已知限制

### Stage A 已补齐（2026-12-04 晚）

| 项 | 实现 | 实测结果 |
|---|---|---|
| UDP 阻断 | Hook `sendto`/`WSASendTo`，非回环丢弃并返回 `WSAECONNREFUSED` | 未注入 `NO-REPLY` → 注入 `BLOCKED` |
| UDP 53 合成 | Hook `connect` 把 UDP:53 改写到本地合成器；中继按查询应答 A→Fake-IP、AAAA→NODATA | netgo 解析 `example.com` 得到 `198.18.0.1`，relay 日志 `A -> fake 198.18.0.1` |
| IPv6 阻断 | `connect`/`ConnectEx` 遇 `AF_INET6` 返回 `WSAEAFNOSUPPORT`；`GetAddrInfoW` 过滤 AAAA | 未注入 `LEAKED` → 注入 `BLOCKED` |
| DnsQuery_W/Ex | 改写 `DNS_RECORDW` 链表中 A 记录的 `IpAddress` | 未注入 `198.18.2.18`(Clash) → 注入 `198.18.0.1`(本合成器) |
| 环形 Fake-IP 表 | 4096 槽定长，`fakeSeq`/`ringPos` 共享计数器，环形覆盖最旧 | 单元测试：填 4596 个域名后表未超容、旧条目被覆盖、近期条目可复用 |

**Stage A 测试结果**（注入 vs 未注入）：

```
注入:   [udp] BLOCKED   [ipv6] BLOCKED   [dns] FAKE-IP   [dnsquery] FAKE-IP
未注入: [udp] NO-REPLY  [ipv6] LEAKED    [dns] REAL-IP   [dnsquery] REAL-IP
TCP 回归: 注入 testprog 拿到 PROCCAGE-UPSTREAM-MARKER，未注入拿到真实 example.com
```

### 两个必须记录的坑

1. **`GetAddrInfoW` 内部会调用 `DnsQueryEx`。** 最初对 AAAA 直接返回 `DNS_INFO_NO_RECORDS`，导致整个解析失败（`lookup example.com: no such host`）。改为 DnsQuery 层不抑制 AAAA，IPv6 只靠 addrinfo 过滤 + connect 拒绝两层，回归通过。
2. **Fake-IP 的字节序在两侧不一致。** C 侧 `htonl` 后存表，Go 侧按主机序算，结果 DNS 应答返回 `1.0.18.198`。统一为"表内网络字节序"，Go 侧分配用 `bits.ReverseBytes32`，应答用 `LittleEndian.PutUint32`。

### 仍需处理

1. **Fake-IP 映射表 LRU 语义是环形覆盖，不是真 LRU**：长时间运行下热点域名可能被冷域名挤掉，会重新分配新地址。功能正确（重新分配），但会消耗地址空间。
2. **未处理纯 `netgo` 之外的边缘路径**：若应用自定义 DOS 解析器直发 UDP，仍依赖 `sendto` 阻断兜底。
3. **未处理 Chromium 沙箱**：Electron/Chromium 的 Network Service 子进程可能拒绝未签名 DLL。PoC 只用纯 Go 程序验证。
4. **`DnsQueryEx` 异步形式未改写**：异步回调后的记录本 hook 看不到；同步形式已覆盖。
5. **`CreateProcessW` 之外的子进程路径**（`CreateProcessAsUserW`、`ShellExecuteEx`）未覆盖。
6. **32 位子进程未支持**：已实现检测并拒绝启动（fail-closed），但没有 `hook32.dll`。

## 4. 建议的下一步

PoC 已证明核心假设成立。进入替换 `internal/engine` 的设计阶段，优先级：

1. 补防火墙死锁实测（需管理员）
2. 补 UDP/IPv6 阻断
3. 补纯 Go resolver 的 DNS 拦截
4. 设计 DLL 与 Go 壳的共享协议（当前是固定结构体，需版本化）
5. 设计 Chromium 双保险（启动参数 + Hook 兜底）

## 5. 目录说明

```
tools/poc/winhook/
├── hook/proccage_hook.c      Hook DLL 源码
├── minhook/                  MinHook (BSD-2-Clause，第三方)
├── relay/main.go             本地中继
├── injector/main.go          挂起注入启动器
├── upstream/main.go          受控 SOCKS5 上游（观测用）
├── observer/main.go          只读连接观测器
├── testprog/main.go          Go 测试程序
├── verify-firewall.ps1       需管理员的防火墙验收脚本
└── bin/                      编译产物（gitignore 排除）
```

第三方 MinHook 的许可证见 `minhook/LICENSE.txt`。
