# ProcCage

ProcCage 是一款轻量级、免费、开源的 Windows 中文透明应用代理工具，由个人长期维护。

在用户本机已运行 Clash Verge Rev（含 TUN 或系统代理）的前提下，ProcCage 可以将指定应用（如 Codex、Antigravity、Edge 等）的网络流量切到独立的专用代理节点，其余软件保持原有网络行为不变，且不修改日常 Clash 配置。

**核心交互原则：添加即生效、移除即恢复、双环境独立、断线不回退、退出不留残留。**

---

## 运行前提

- **系统**：Windows 10 / Windows 11（x64）。
- **依赖软件**：
  - 本机已安装并运行 **Clash Verge Rev**（ProcCage 复用其 Mihomo 核心启动独立子进程，不修改你的订阅、日常节点、TUN 或系统代理）。
  - **Microsoft Edge WebView2 Runtime**（Wails 桌面界面运行依赖，Windows 11 默认自带）。
- **权限与驱动说明**：
  - `ProcCage.exe` 主界面始终以**普通用户权限**运行，**不注册常驻 Windows 服务**，也**不要求预装 ProxyBridge**。
  - 当你添加/启用受管应用，或重启软件后点击「启用透明代理」时，会按需触发**一次管理员权限（UAC）提示**，以启动随包附带的提权网络组件 `bin\ProcCageHelper.exe` 并加载微软签名的 `WinDivert64.sys` 驱动。
  - 因涉及内核态网络数据包驱动（WinDivert），部分安全软件或 Windows 安全中心可能会产生拦截或误报，请根据自身环境决定是否放行（本项目不承诺零误报）。

---

## 使用方法

1. 保持本机 Clash Verge Rev 正常运行，启动 `ProcCage.exe`。
2. 点击「选择节点」，从当前订阅的静态节点中选择专用节点并应用；主界面会通过专用通道检测并显示实际出口信息（默认每 5 分钟监测，出口变化时提醒，不会自动断网）。
3. 点击「+ 添加应用」从列表选择，或直接将 `.exe` 程序 / `.lnk` 快捷方式拖入主窗口：
   - 快捷方式仅解析目标 `.exe` 路径，不执行快捷方式携带的启动参数。
   - **添加即生效**：已运行的应用无需重启，后续新连接（以及打断后的长连接重建）会自动走专用通道。
   - **普通方式打开**：平时直接从桌面、任务栏或开始菜单打开应用即可，无需通过 ProcCage 启动。
4. 在应用列表中，可通过开关随时停用/启用代理，或点击 `×` 移除应用；停用或移除后立即恢复原有网络，不关闭用户应用。
5. 点击「断开通道」会停止独立 Mihomo 核心并保持已启用应用处于**阻断状态**（防止静默回退到日常 Clash 或直连），同时保留应用本地回环 IPC 通信和窗口状态；重新点击「连接通道」恢复联网。
6. 关闭窗口最小化到托盘继续运行；从托盘选择「退出」将自动解除全部管控、结束提权组件与独立 Mihomo 核心。

---

## 退出与卸载行为

- **正常退出、崩溃或被强杀**：提权组件 `ProcCageHelper.exe` 同时监听主控管道断开与父进程句柄退出；任一触发都会立即停止自身网络拦截、关闭自身 WinDivert 句柄并退出，独立 Mihomo 通过 Windows Job Object 自动回收。
- **不留断网规则**：ProcCage 不写入持久化防火墙阻断规则，不修改日常 Clash 配置，退出时也不强行卸载其他软件可能正在使用的共享 WinDivert 驱动。
- **直接删除**：完全退出 ProcCage 后，直接删除程序目录即可，不会影响本机正常联网。

---

## 架构概览

- **主程序**（`ProcCage.exe`）：Go / Wails 普通权限中文界面、配置管理、Clash 环境自动发现、出口监测、托盘与单实例锁。
- **独立专用核心**：复用本机 Clash Verge 的 Mihomo 核心，为所选单个静态节点生成临时私密配置并绑定物理出站接口，避免被日常 Clash TUN 回环截获。
- **透明网络接入层**（`bin\ProcCageHelper.exe` + `bin\ProxyBridgeCore.dll` + `bin\WinDivert.dll` + `bin\WinDivert64.sys`）：
  - 基于 ProxyBridgeCore V4.4.0（MIT）最小定制，按完整可执行文件路径匹配受管应用及其自身目录下的专属辅助进程（排除 `node.exe`、`python.exe`、`git.exe` 等共享工具）。
  - 动态识别日常 Clash 本地代理监听端口，将受管应用发往回环代理入口（IPv4/IPv6）的连接透明改道至独立 Mihomo（通道断开时阻断），兼容日常 Clash TUN 与系统代理同时开启。
  - 移除了上游 ProxyBridge 的 `netsh` 持久化防火墙写入逻辑。

---

## 支持范围与已知限制

- **节点范围**：仅支持读取当前 Clash Verge 生效配置中的静态节点；Provider、复杂 `dialer-proxy` 代理链等未验证配置类型不会自动兜底。
- **验证状态**（日常 Clash TUN + 系统代理双开环境）：
  - **Edge**：已完成真实透明代理出口切换、动态增删、断流阻断、重连恢复及主控强杀清理实测。
  - **Codex**：已完成真实 AI 对话走专用通道、断流阻断及重连恢复实测（按完整路径覆盖 `ChatGPT.exe`、`Codex.exe` 及 `resources\codex.exe` 等专属进程，未接管共享 `node.exe`）。
  - **Antigravity**：已自动覆盖安装目录下的 `Antigravity.exe` 与 `resources\bin\language_server.exe`；因自动化开发会话运行于当前 Antigravity 实例，最终真实断流与对话验收需用户在独立操作中确认。
- **协议与 DNS 边界**：
  - IPv4 TCP、IPv6 TCP、UDP（经独立 Mihomo SOCKS5 UDP）已验证。
  - Windows 系统 DNS（`getaddrinfo`）由 `svchost.exe (dnscache)` 发起，ProxyBridge 通过被动旁听明文 UDP/53 响应回填域名。若应用使用 DoH/DoT 或恰好命中日常 Clash 未过期且未被旁听到的 Fake-IP 缓存，可能出现偶发解析失败；读系统代理的 HTTP/HTTPS 应用因直接改道至独立 Mihomo 远端解析，不受此限制。
- **定位边界**：ProcCage 面向正常桌面应用分流，不是恶意软件隔离沙箱，不承诺对抗主动逃逸，也不承诺兼容所有 Windows 软件；单次出口查询结果仅反映专用通道当前出口，不等于全协议安全证明。
- **敏感数据**：节点凭据与订阅仅在本地临时处理，配置位于程序同目录 `data\config.json`，请勿公开分享。

---

## 从源码构建

需要 Windows x64、Go 1.23+、MinGW-w64 GCC、Node.js、Wails CLI v2 及未修改的 [WinDivert 2.2.2](https://github.com/basil00/WinDivert/releases)（`WinDivert.dll` 与 `WinDivert64.sys`）。

在仓库根目录执行：

```powershell
.\scripts\build-release.ps1 -WinDivertBinDir "C:\WinDivert-2.2.2-A\x64"
```

- 正式可执行文件输出至 `build\bin\ProcCage.exe`（配套网络组件位于 `build\bin\bin\`）。
- 干净的可分发发布目录输出至 `build\release\ProcCage-windows-amd64\`（不含个人配置与测试工具）。

---

## 开源许可与第三方声明

- **ProcCage**：采用 [Apache License 2.0](LICENSE)。
- **ProxyBridgeCore**：基于 [InterceptSuite/ProxyBridge](https://github.com/InterceptSuite/ProxyBridge)（V4.4.0，[MIT License](native/proxybridge/licenses/LICENSE-ProxyBridge.txt)）进行最小定制，完整定制 C 源码位于仓库 [native/proxybridge/](native/proxybridge/)。
- **WinDivert**：随包分发未修改的官方二进制（`WinDivert.dll`、`WinDivert64.sys`，2.2.2），遵循 [GNU Lesser General Public License v3 (LGPLv3) / GPLv2](native/proxybridge/licenses/LICENSE-WinDivert.txt)，官方源码获取地址：https://github.com/basil00/WinDivert 。
- **Mihomo**：运行时动态复用用户本机已安装的 Clash Verge Mihomo 核心（GPLv3），不随 ProcCage 发布包内置分发。
