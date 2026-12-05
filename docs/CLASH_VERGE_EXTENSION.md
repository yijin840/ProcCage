# ProcCage 专用入口：Clash Verge 全局扩展脚本

目标：给 ProcCage 一个**独立策略组**和**独立端口**（`ProcCage-Node` + `127.0.0.1:7898`），让它切换节点时**完全不影响**你原有的策略组、节点选择和 7897 端口。

> **为什么必须这么做**：ProcCage 设计上是零回退的——它只连专用端口，专用端口不存在就拒绝保护，不会退到 7897。所以没有这个脚本，ProcCage 会一直显示「专用入口未建立」。

## 为什么不用修改订阅

Clash Verge 每次更新订阅都会重写配置，直接改订阅 YAML 会被覆盖，而且不同订阅的节点名和结构各不相同。全局扩展脚本由 Clash Verge 在**每次生成配置后**执行，不碰订阅文件本身，升级订阅也不会丢。

## 原理

```text
Clash Verge 生成配置
      ↓
全局扩展脚本（下面这段）往配置里追加：
  · 策略组 ProcCage-Node（select 类型，成员 = 你的节点）
  · 监听 127.0.0.1:7898 的 socks 入口，出口固定走 ProcCage-Node
      ↓
ProcCage 通过 REST API 只读写 ProcCage-Node 这一个组
你原有的策略组、节点选择、7897 端口一概不动
```

## 一、合并（保留你已有的扩展脚本）

**关键：不要清空原有内容。** 扩展脚本是一个 `main(config)` 函数，Verge 只会调用一次。如果你已经写了自己的脚本，把 ProcCage 的逻辑**合并进同一个 main 里**即可。

### 情况 A：你还没有任何扩展脚本

1. 打开 Clash Verge → 设置 → **全局扩展脚本**（Global Merge / Script）
2. 粘贴下面整段脚本，保存

### 情况 B：你已经有自己的扩展脚本

在你现有 `main(config)` 的 **`return config` 之前**，插入下面标记出的这段，两段共用同一个 `config` 对象，互不覆盖：

```javascript
function main(config) {
  // ... 你原有的逻辑 ...

  // ===== ProcCage 片段开始 =====
  const GROUP = "ProcCage-Node";
  const PORT = 7898;
  const skip = new Set(["DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"]);
  const names = (config.proxies || [])
    .map(p => p && p.name)
    .filter(n => n && !skip.has(n) && !String(n).startsWith("自动选择"));
  if (names.length) {
    config["proxy-groups"] = (config["proxy-groups"] || []).filter(g => g.name !== GROUP);
    config["proxy-groups"].unshift({ name: GROUP, type: "select", proxies: names });
    config.listeners = (config.listeners || []).filter(l => l.name !== "proccage-socks");
    config.listeners.push({
      name: "proccage-socks", type: "socks", listen: "127.0.0.1",
      port: PORT, proxy: GROUP
    });
  }
  // ===== ProcCage 片段结束 =====

  return config;
}
```

脚本只做两件事：建组、开端口，不改写任何现有条目。

### 完整脚本（情况 A 直接复制）

ProcCage 界面里「节点选择 → 一键复制脚本」复制的就是这段：

```javascript
function main(config) {
  const GROUP = "ProcCage-Node";
  const PORT = 7898;

  const skip = new Set(["DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"]);
  const names = (config.proxies || [])
    .map(p => p && p.name)
    .filter(n => n && !skip.has(n) && !String(n).startsWith("自动选择"));

  if (!names.length) return config;

  config["proxy-groups"] = (config["proxy-groups"] || []).filter(g => g.name !== GROUP);
  config["proxy-groups"].unshift({ name: GROUP, type: "select", proxies: names });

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

## 二、刷新生效

**保存脚本不会自动生效**，必须让 Verge 重新生成一次配置：

1. 保存脚本
2. 到「订阅」页，对当前使用的订阅点一次「刷新」或「重新应用」
3. 回到 ProcCage，点节点卡的「选择节点」→ 看到 `ProcCage-Node` 的成员列表即成功

验证命令行方式（在终端执行，有输出即生效）：

```powershell
netstat -ano | findstr :7898
```

## 三、移除与恢复

### 通过 Clash Verge 移除

1. 打开全局扩展脚本，**只删除 ProcCage 片段**（`ProcCage-Node` / `7898` / `proccage-socks` 相关部分）
2. 保留你自己的其他脚本内容
3. 保存后再次刷新订阅
4. 确认端口已释放：

```powershell
netstat -ano | findstr :7898
```

无输出即已恢复。

### 通过恢复脚本移除 ProcCage 的系统侧残留

如果主程序打不开，用发行目录中的：

```text
recover-proccage.cmd   ← 双击，自动请求管理员权限
recover-proccage.ps1   ← 或手动执行
```

它清理 `ProcCage-*` 防火墙规则与 `ProcCage` 开机任务，并在末尾输出上面这段 Clash 扩展脚本的恢复步骤。**它不会碰你的 Clash 配置**——Clash 侧始终需要你手动移除脚本。

## 在 ProcCage 里配置

**默认什么都不用填。** 自动模式会自己发现本机控制接口与 7898 端口。

只有两种情况需要切到**手动配置**（设置 → Clash 连接方式）：

1. **专用端口不是 7898**：修改脚本里的 `PORT`，然后在 ProcCage 里填写同一个端口号。两处必须一致。
2. **控制接口无法自动发现**：填入 `127.0.0.1:<端口>`。仅接受本机回环地址——控制 secret 不会发往其他主机。

手动模式下 ProcCage **优先**尝试你填的地址，再退回自动发现；自动模式则完全忽略手动字段，避免过期填写覆盖当前配置。

ProcCage 只会对 `PUT /proxies/ProcCage-Node` 发起请求，并且先校验：该组存在、类型是 `Selector`、目标节点确实属于该组。任何不满足都被拒绝，不会波及你的其他策略组。

## 隔离性

| 项目 | 你的原有设置 | ProcCage |
|---|---|---|
| 端口 | 7897（mixed） | 7898（socks） |
| 策略组 | 你自己的组 | `ProcCage-Node` |
| 节点选择 | 你选你的 | ProcCage 只切自己那组 |
| 订阅文件 | 不改 | 不改 |

切换 `ProcCage-Node` 的节点不会影响你现有组里选中的节点。

## `proxy-providers` 兼容性（重要）

上面脚本的成员来自 `config.proxies`（静态节点列表）。

**如果你的订阅使用 `proxy-providers`（provider 方式加载节点），脚本可能生成不了成员——这一点尚未经过实测验证，ProcCage 不在界面或文档中声称已支持。**

如果启用脚本后 `ProcCage-Node` 是空的，说明你的节点来自 provider 而非 `proxies`。此时不要反复重装脚本，按下面排查：

1. 确认订阅确实包含静态节点（`proxies:` 段非空）
2. 如果完全依赖 provider，需要把 provider 的 `use` 引用加入组内，这属于脚本定制，不在当前支持范围内

这一项已列入 [SECURITY.md](../SECURITY.md) 的未验证清单。

## 排错

**显示「专用入口未建立」**

- 脚本没保存，或保存后没刷新订阅 → 重做「二、刷新生效」
- 7898 被其他程序占用 → 换一个端口，两处同步改

**显示「未选择节点」**

入口是通的，只是组里没选节点。**这不代表脚本有问题**，不要去重装脚本。到节点列表选一个并点「应用节点」即可。

**显示「配置错误」**

- 组存在但不是 `select` 类型 → 检查脚本里 `type: "select"`
- 组里没有成员 → 见上面 `proxy-providers` 一节

**显示「Clash 未运行」**

ProcCage 连你的 7897 都探不到。先确认 Clash Verge 在运行、混合端口是 7897（设置里可改）。

**切换后 ProcCage 里没变化**

节点必须点「应用节点」才生效——单击只是高亮选中，这是为了防误触。应用时 ProcCage 会先暂停通道、断开旧连接，切换并复验通过后才恢复。
