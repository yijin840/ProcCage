# 当前技术说明

ProcCage 使用 Go/Wails 与原生托盘，普通权限运行。产品路径由 `app.go`、`api.go`、`lightweight.go` 和 `dedicated_api.go` 协调；`internal/config` 保存配置，`internal/discovery` 和 `internal/icons` 发现应用和提取图标，`internal/mihomo` 发现 Clash 控制接口并管理独立核心，`internal/control` 执行专用出口查询。

用户选择节点后，从本机 Clash Verge 生效配置中取出该静态节点，生成独立 Mihomo 配置，仅监听本机端口，不启用系统代理或 TUN，也不选择其他节点兜底。目标应用使用本次启动的代理参数和环境变量；是否覆盖全部实际业务依赖应用本身，不能视为系统级透明接管。

订阅关联使用当前 Clash Verge 配置项及地址的哈希，不保存订阅地址到关联字段。选择节点时保存该标识；运行期间确认订阅改变后停止自有核心、清除选择。短暂读取失败通过连续检查处理；订阅刷新和日常节点变化本身不触发切换。旧记录缺少标识时需重新选择。

节点切换后重新建立出口基准；监测约五分钟一次，失败退避，变化只提示。切换使用序号丢弃旧查询结果。手动断开仅停止自有核心，重连优先复用端口，端口被占时提示重启目标应用。

配置为 EXE 同目录 `data/config.json`；日志为 `data/logs/`，不应包含节点凭据。异常终止使用仅绑定自有核心的 Windows Job Object。旧 Hook、Relay 和持久化防火墙实现保留为历史资产，不属于当前正式路径。

构建：`wails build -o ProcCage.exe -nosyncgomod`；测试：`go test ./...`。详见 [README](README.md) 与 [后续事项](docs/NEXT_STEPS.md)。
