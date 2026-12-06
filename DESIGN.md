# ProcCage 架构与设计说明

ProcCage 只解决一个问题：**依托用户已有的 Clash 环境，让指定 Windows 应用独立使用另一个代理节点**，并保持轻量、通用、低侵入、退出无残留与个人可长期维护。

## 1. 模块组成

| 模块 | 路径 | 职责 |
| :--- | :--- | :--- |
| 桌面主程序（普通权限） | `main.go`、`app.go`、`api.go`、`lightweight.go`、`dedicated_api.go`、`frontend/` | Go + Wails 中文桌面界面、系统托盘、单实例锁、文件拖放、配置持久化与状态协调 |
| 应用发现与图标 | `internal/discovery/`、`internal/icons/` | 通用运行中桌面应用发现、`.lnk` 快捷方式目标解析、Windows PE 显示名提取、路径去重与图标提取 |
| 专用核心管理 | `internal/mihomo/` | 发现本机 Clash Verge 配置与 Mihomo 核心，为单个静态节点生成临时私密配置，绑定物理出站接口并用 Job Object 托管生命周期 |
| 出口与环境观测 | `internal/control/`、`internal/channel/`、`internal/config/` | 专用出口 IP/地区/ASN 检测与定时监测、Clash 本地端口探测与配置读写 |
| 透明接入控制 | `internal/transparent/`、`cmd/proccage-helper/` | 按需 UAC 拉起提权子进程 `ProcCageHelper.exe`，通过私有 ACL 命名管道同步策略，并由管道断连与父进程退出双看门狗保证无残留 |
| 定制转发核心 | `native/proxybridge/` | 基于 ProxyBridge V4.4.0（MIT）最小定制的 `ProxyBridgeCore.dll` + 未修改的 WinDivert 2.2.2 |

## 2. 核心数据流

1. **独立专用通道**：
   - 从本机 Clash 生效配置读取所选静态节点，生成仅监听 `127.0.0.1:<ephemeral>` 的独立 Mihomo 配置（不启用系统代理和 TUN），显式绑定物理默认出站网卡，避免上游连接被日常 Clash TUN 截获。
2. **纯回环透明接管**：
   - `ProcCageHelper.exe` 加载 `ProxyBridgeCore.dll` 与 `WinDivert64.sys`，按应用完整可执行路径（自动覆盖同目录下专属辅助进程，排除 `node.exe`、`python.exe` 等共享工具）匹配受管应用。
   - 所有内部中继套接字（IPv4/IPv6 TCP、IPv4/IPv6 UDP、本机 SOCKS5 UDP Associate）均**仅绑定 `127.0.0.1` / `[::1]`**，不暴露任何非回环监听，从根源避免触发 Windows Defender 防火墙入站弹窗与自动持久化规则。
   - WinDivert 将受管应用的出站流量改写至回环中继，同时在连接表中记录原始源地址与网卡索引（`if_idx`/`sub_if_idx`），回包时还原原始地址与接口注入；同时动态拦截受管应用发往日常 Clash 本地代理端口的连接并改道至独立 Mihomo（通道断开时同步阻断）。
3. **无残留退出保障**：
   - 正常退出通过命名管道发送 `shutdown` 停止引擎并退出 `ProcCageHelper.exe`；
   - 主程序异常崩溃或被强杀时，命名管道立即断连且父进程句柄触发 `WaitForSingleObject`，`ProcCageHelper.exe` 自动停止 WinDivert 句柄并退出，独立 Mihomo 由 Windows Job Object 自动终止。

## 3. 设计边界

- 配置文件与日志位于程序同目录 `data/` 下，方便绿色便携与直接删除卸载。
- 通用性来源于减少硬编码和特殊假设（通用运行中应用扫描、通用 `.exe`/`.lnk` 拖放、PE 显示名提取、保留自动发现与手动配置入口），而非为每个应用或客户端编写专用适配器。
- 构建脚本见 [scripts/build-release.ps1](scripts/build-release.ps1)，CI 与自动发布见 [.github/workflows/windows.yml](.github/workflows/windows.yml)。
