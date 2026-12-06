# ProcCage

ProcCage 是 Windows 中文托盘工具，可为指定应用配置独立于日常 Clash 策略的节点。它依赖本机已运行的 Clash Verge Rev，并复用其 Mihomo 核心启动独立子进程；不修改 Clash 的订阅、日常节点、TUN 或系统代理。

> 当前为开发候选版：Codex 桌面版与最新版本的退出、资源回收尚待人工验收。应用通过启动参数和代理环境变量接入，不能保证所有应用、子进程及协议都遵循代理；请勿将其作为敏感流量的唯一保护。

## 使用

1. 在 Windows 10/11 x64 安装 WebView2、Clash Verge Rev，并启动 Clash 实际代理服务。
2. 启动 `ProcCage.exe`，从节点列表选择专用节点，添加应用并启用；已有应用实例需自行关闭后通过 ProcCage 启动。
3. 在主界面检测出口、查看状态，按需连接或断开专用通道。节点可手动测延迟；测速不是带宽测试。
4. 关闭窗口进入托盘；从托盘退出才结束管理。退出不会关闭受管应用，但应用可能需要重新打开才能恢复原网络。

上次成功选择的节点和当前 Clash 订阅关联保存。同一订阅刷新或日常策略切换不会因为配置内容改变而取消选择；订阅或地址变化后程序停止自有核心并要求重新选择。旧版选择没有订阅标识时需重新选择一次。

出口查询仅通过专用入口；默认约每五分钟检测，失败退避。出口变化仅提示，不会自动断网；数据源不可用不等于代理不可用。

## 已知限制

- 当前独立核心从本机 Clash Verge 生效配置读取所选静态节点。provider、不同协议及第三方应用的兼容性尚未全面验证。
- Antigravity 在 TUN 开启时完成过一次真实对话；停止专用核心后测试请求进入重试。Codex 桌面版尚未完成真实对话与故障验收。
- 网络采样可能漏掉短连接、UDP、DNS 或辅助进程；请求失败和单次出口查询均不能证明没有未经授权的通信。
- 软件退出或崩溃后不承诺持续保护。不会安装持久阻断规则；自有核心使用 Windows Job Object 回收，最新版异常退出仍需人工确认。
- 节点凭据与订阅地址仅在本地处理；配置 `data/config.json` 可能含本地敏感信息，不要公开分享。

## 构建与依赖

需要 Windows、Go、Node.js、Wails CLI 和 WebView2。仓库根目录执行：

```powershell
wails build -o ProcCage.exe -nosyncgomod
```

产物为 `build/bin/ProcCage.exe`，配置位于程序同目录的 `data/config.json`。程序复用已安装的 Mihomo（GPLv3）作为独立子进程；WebView2 是 Wails 运行依赖。第三方组件适用各自许可证。技术细节见 [DESIGN.md](DESIGN.md)，当前验收状态见 [后续事项](docs/NEXT_STEPS.md)。

本项目采用 [Apache License 2.0](LICENSE)。
