# ProcCage

ProcCage 是一款轻量级、通用、免费开源的 Windows 应用代理辅助工具，由个人长期维护。

依托用户本机已有的 Clash 环境，ProcCage 可以将你指定的任意 Windows 应用（如浏览器、开发工具、AI 客户端等）独立切到另一个代理节点，其余软件保持原有网络行为不变，且不修改日常 Clash 配置。

> **核心原则**：连接后生效、移除即恢复、双环境独立、断线不回退、退出无残留。

---

## 为什么做 ProcCage？

很多时候，你的日常 Clash 正在使用一个节点（例如日本/香港），但个别软件需要长期走另一个固定地区节点（例如美国），而你又不希望折腾分流规则、不想修改日常 Clash 配置、也不想每次通过启动器重新打开软件。

ProcCage 只解决这一个问题：
- **不替代 Clash**：复用本机已有 Clash 节点与核心，不做完整代理客户端。
- **不改启动方式**：平时怎么打开软件还怎么打开，已运行的应用加入后新连接自动走专用通道。
- **低侵入无残留**：免安装、不注册常驻 Windows 服务、仅绑定本机回环监听（不弹出 Windows 防火墙公用/专用网络授权提示、不产生持久化防火墙规则），退出即完全解除管控。

---

## 运行前提

- **系统**：Windows 10 / Windows 11（64 位 `x64`）。
- **已有环境**：
  - 本机已安装并运行 **Clash Verge Rev**（默认自动发现配置与 Mihomo 核心；支持在设置中手动配置控制接口地址与核心路径）。
  - **Microsoft Edge WebView2 Runtime**（Windows 11 默认自带）。
- **权限说明**：
  - `ProcCage.exe` 主界面始终以普通用户权限运行，不注册常驻服务。
  - 在首次连接通道并接管应用流量时，会按需弹出**一次管理员授权（UAC）**，用于启动随包附带的辅助进程 `bin\ProcCageHelper.exe` 并按需加载微软签名的 `WinDivert64.sys` 驱动；完全退出时关闭拦截句柄，并尝试停止本目录中空闲的临时驱动。
  - 因涉及内核态数据包转发驱动（WinDivert），部分安全软件可能会产生拦截或误报，请根据自身环境决定是否放行（本项目不承诺零误报）。

---

## 快速上手

1. 从 [Releases](https://github.com/yijin840/ProcCage/releases) 下载最新压缩包（如 `ProcCage-v1.0.5-windows-amd64.zip`）并解压到任意目录。
2. 保持本机 Clash 正常运行，双击运行 `ProcCage.exe`。
3. 点击 **「选择节点」**，从当前订阅的静态节点中选一个专用节点并点击 **「应用节点」**；主界面会自动检测并展示该专用通道的实际出口 IP 与地区（约每 5 分钟后台复查一次，变化时仅提醒，不会自动断网）。
4. 添加需要走专用通道的应用（任选其一）：
   - 点击 **「+ 添加应用」**，直接勾选当前正在运行的桌面应用，或点击 **「手动选择程序」** 选择 `.exe` / `.lnk`；
   - 直接将桌面快捷方式（`.lnk`）或程序文件（`.exe`）拖入主窗口或添加应用窗口（快捷方式仅解析目标 `.exe` 路径，不执行启动参数）。
   - 对于 ExampleApp 等使用 WebView2 的应用，只需添加宿主程序（如 `ExampleApp.exe`）。ProcCage 会沿连续的 WebView2 父进程查找宿主，无需把共享的 `msedgewebview2.exe` 加入列表。已有独立规则优先，无法确认宿主时保留原有匹配结果。
5. 点击 **「连接通道」**（如尚未授权，此时确认一次 UAC），列表中已启用的应用立即开始走专用通道。
6. 日常使用中：
   - 可随时通过应用右侧开关停用/启用，或点击 `×` 移除，**立即恢复原有网络且不关闭你的软件**；
   - 点击 **「断开通道」** 会停止专用通道并保持已启用应用处于阻断状态（防止静默回退到日常 Clash 或直连），重新点击 **「连接通道」** 恢复联网；
   - 点击窗口右上角 `×` 最小化到系统托盘继续运行，从托盘菜单选择 **「退出」** 彻底解除管控并退出。

---

## 退出与卸载

- **正常退出、主程序崩溃或主程序被强杀**：`ProcCageHelper.exe` 同时监听控制管道断开与父进程句柄退出，任一触发都会立即停止拦截、关闭 WinDivert 句柄并退出；独立 Mihomo 子进程通过 Windows Job Object 自动回收。
- **不留系统副作用**：不修改日常 Clash 配置，不写入持久化防火墙规则，本地中继仅监听 `127.0.0.1` / `[::1]`，不会诱导 Windows 自动创建入站防火墙放行规则。
- **直接卸载**：从托盘退出后，助手会核对 WinDivert 服务路径和启动类型，再检查驱动是否空闲。其他程序仍在使用、路径不匹配或检查失败时会跳过停止，并记录到 `data/logs/transparent-helper.log`。强制结束助手也可能留下驱动占用。若文件仍被占用，请在重启 Windows 后、重新启动相关程序前删除目录。

---

## 支持范围与已知限制

- **客户端与节点范围**：默认自动发现 Clash Verge Rev 的生效配置与 Mihomo 核心，并保留手动配置入口；仅支持当前生效配置中的静态节点，Provider、复杂 `dialer-proxy` 链等未验证类型不会自动兜底。
- **协议与 DNS 边界**：
  - 支持 IPv4 TCP、IPv6 TCP 与 UDP（经独立 Mihomo SOCKS5 UDP 转发）。
  - 动态识别日常 Clash 本地代理端口，可将同时开启日常 Clash TUN 与系统代理的受管应用流量统一改道至专用通道（通道断开时同步阻断）。
  - Windows 系统 DNS 由 `svchost.exe (dnscache)` 统一发起；若应用使用 DoH/DoT 或恰好命中日常 Clash 未过期且未被旁听到的 Fake-IP 缓存，个别连接可能解析失败；走系统代理的 HTTP/HTTPS 应用由独立 Mihomo 远端解析，不受此限制。
- **非沙箱声明**：ProcCage 是面向正常桌面应用分流的辅助工具，不是恶意软件隔离沙箱，不承诺对抗主动逃逸，也不承诺兼容所有 Windows 软件；出口检测结果仅代表专用通道当前出口，不构成全协议安全证明。
- **隐私与安全**：配置文件默认保存在程序同目录 `data\config.json`，运行日志位于 `data\logs\`；分享日志或诊断信息前请先核对，切勿公开节点订阅或凭据。

---

## 从源码构建

需要 Windows x64、Go 1.24+、MinGW-w64 GCC、Node.js 20+、Wails CLI v2（`v2.12.0`）以及未修改的 [WinDivert 2.2.2](https://github.com/basil00/Divert/releases/tag/v2.2.2)（`WinDivert.dll` 与 `WinDivert64.sys`）。

在仓库根目录执行：

```powershell
.\scripts\build-release.ps1 -WinDivertBinDir "C:\WinDivert-2.2.2-A\x64"
```

构建产物（统一输出至 `build\release\`，不再产生冗余的 `build\bin\bin` 目录）：
- 干净发布目录与压缩包：`build\release\ProcCage-windows-amd64\` 与 `build\release\ProcCage-windows-amd64.zip`

更多实现细节见 [DESIGN.md](DESIGN.md)，安全边界见 [SECURITY.md](SECURITY.md)，版本变更见 [CHANGELOG.md](CHANGELOG.md)。

---

## 开源许可与第三方声明

- **ProcCage**：采用 [Apache License 2.0](LICENSE)。
- **ProxyBridgeCore**：基于 [InterceptSuite/ProxyBridge](https://github.com/InterceptSuite/ProxyBridge)（V4.4.0，[MIT License](native/proxybridge/licenses/LICENSE-ProxyBridge.txt)）进行最小定制（完整路径匹配、回环专属监听、移除持久化 `netsh` 防火墙逻辑、支持 Clash 本地端口改道与 PID 排除），完整定制 C 源码位于 [native/proxybridge/](native/proxybridge/)。
- **WinDivert**：随发布包分发未修改的官方二进制（`WinDivert.dll`、`WinDivert64.sys`，2.2.2），遵循 [GNU Lesser General Public License v3 (LGPLv3) / GPLv2](native/proxybridge/licenses/LICENSE-WinDivert.txt)，官方源码仓库：https://github.com/basil00/Divert 。
- **Mihomo**：运行时动态复用用户本机已安装的 Mihomo 核心（GPLv3），不随 ProcCage 发布包分发。
