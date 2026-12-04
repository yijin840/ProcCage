# 双节点互不干扰：Clash Verge 全局扩展脚本

目标：给 ProcCage 一个**独立策略组**和**独立端口**，让它的节点切换与电脑原有的策略组、节点选择、7897 端口完全隔离。

## 为什么不用修改订阅

Clash Verge 每次更新订阅都会重写配置，直接改订阅 YAML 的脚本会被覆盖，而且不同订阅的节点名和结构各不相同。全局扩展脚本由 Clash Verge 在**每次生成配置后**执行，不碰订阅文件本身，升级订阅也不会丢。

## 原理

```text
Clash Verge 生成配置
      ↓
全局扩展脚本（下面这段）往配置里追加：
  · 策略组 ProcCage-Node（select 类型，成员 = 你选的节点）
  · 监听 127.0.0.1:7898 的 socks 入口，出口固定走 ProcCage-Node
      ↓
ProcCage 通过 REST API 只读写 ProcCage-Node 这一个组
你原有的策略组、节点选择、7897 端口一概不动
```

## 安装步骤

1. 打开 Clash Verge → 设置 → **全局扩展脚本**（Global Merge / Script）
2. 把下面这段粘贴进去并保存
3. 在「订阅」里对当前订阅点一次「刷新」或重新应用，让脚本生效

## 脚本

```javascript
// ProcCage 专用入口：独立策略组 + 独立端口，不触碰原有配置。
function main(config) {
  const GROUP = "ProcCage-Node";
  const PORT = 7898;

  // 只纳入真实可用节点，跳过内置策略与规则类条目。
  const skip = new Set(["DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"]);
  const names = (config.proxies || [])
    .map(p => p && p.name)
    .filter(n => n && !skip.has(n) && !String(n).startsWith("自动选择"));

  if (!names.length) return config;          // 没有节点就什么都不做

  // 组已存在时不重复追加，避免多次刷新后堆叠。
  config["proxy-groups"] = (config["proxy-groups"] || []).filter(g => g.name !== GROUP);
  config["proxy-groups"].unshift({
    name: GROUP,
    type: "select",
    proxies: names,
  });

  // 专用监听端口，出口固定为 ProcCage-Node。
  config.listeners = (config.listeners || []).filter(l => l.name !== "proccage-socks");
  config.listeners.push({
    name: "proccage-socks",
    type: "socks",
    listen: "127.0.0.1",
    port: PORT,
    proxy: GROUP,
  });

  return config;
}
```

约 30 行，只做两件事：建组、开端口。没有改写任何现有条目。

## 在 ProcCage 里配置

1. 把 ProcCage 的 **Clash 本地端口**设为 `7898`（设置页可改）
2. 设置页「Clash 可用节点」区域点「读取节点」，应能看到 `ProcCage-Node` 的成员
3. 选中一个节点即可切换

ProcCage 只会对 `PUT /proxies/ProcCage-Node` 发起请求，并且会先校验：
- 该组存在且类型是 `Selector`
- 目标节点确实属于该组

任何不满足的情况都会被拒绝，不会波及你的其他策略组。

## 隔离性说明

| 项目 | 原有 | ProcCage |
|---|---|---|
| 端口 | 7897（mixed） | 7898（socks） |
| 策略组 | 你自己的组 | `ProcCage-Node` |
| 节点选择 | 你选你的 | ProcCage 只切自己那组 |
| 订阅文件 | 不改 | 不改 |

切换 `ProcCage-Node` 的节点不会影响你现有组里选中的节点，两者是独立的 selector。

## 排错

**读不到节点 / 提示未找到专用策略组**

- 扩展脚本没生效：在 Clash Verge 里重新应用一次订阅
- 脚本里 `names` 为空：当前订阅没有可用 proxies，先确认订阅正常
- 端口填错：ProcCage 设置页的端口必须是 `7898`，不是 `7897`

**想让 ProcCage 用别的端口**

同时改两处：脚本里的 `PORT`，和 ProcCage 设置页的 Clash 本地端口。两个值必须一致。

**切换后 ProcCage 里没变化**

ProcCage 的本地中继在上游端口变化后需要重新探测。改完端口后重启一次 ProcCage 即可。

## 与旧方案的区别

早期设计是让 ProcCage 直接改写 Clash Verge 的订阅 YAML 来插入策略组。放弃的原因：

- 订阅更新会覆盖改动
- 不同订阅的节点名、结构差异大，解析容易出错
- 需要读写包含密码的配置文件，风险面更大

扩展脚本由 Clash Verge 自己在内存里执行，ProcCage 既不需要读订阅文件，也不需要写它。
