// Package channel decides whether ProcCage has a usable dedicated Clash path.
//
// The central rule of this package is that there is no fallback. The user's own
// mixed port is never dialled as an upstream. If the dedicated listener is
// missing, ProcCage reports that and refuses to protect anything, because a
// silent fallback would route managed traffic through a channel where the
// dedicated node selection has no effect - which looks like success while
// destroying the isolation the product exists to provide.
package channel

import "fmt"

// State enumerates the five first-run / not-ready conditions the UI must tell
// apart. They are deliberately distinct: showing "copy the extension script"
// when the only problem is that no node is selected sends the user to fix
// something that is already correct.
type State string

const (
	// StateReady means the dedicated listener answers and a node is selected.
	StateReady State = "ready"
	// StateClashDown means no Clash core is reachable at the user's own port.
	// Nothing else can be diagnosed until Clash itself runs.
	StateClashDown State = "clash_down"
	// StateNoEntry means Clash runs but the dedicated listener is absent, which
	// in practice means the extension script is not enabled.
	StateNoEntry State = "no_entry"
	// StateNoNode means the dedicated listener answers but the dedicated group
	// has no node selected.
	StateNoNode State = "no_node"
	// StateConfigError means the dedicated group exists but its shape is wrong
	// (missing, empty, or not a selector), so a switch could not be applied.
	StateConfigError State = "config_error"
	// StateVerifyFailed means a channel was reported up but the real upstream
	// probe failed, so protection cannot be asserted.
	StateVerifyFailed State = "verify_failed"
)

// Facts is the observed input to Decide. Every field is a real probe result;
// none is inferred from a previous state.
type Facts struct {
	// ClashRunning is true when the user's own mixed port answers a SOCKS
	// handshake. It only ever proves Clash is up; it is never used as an
	// upstream.
	ClashRunning bool
	// EntryAlive is true when the dedicated port answers.
	EntryAlive bool
	// GroupFound is true when the dedicated policy group is readable.
	GroupFound bool
	// GroupMembers is the node count inside the dedicated group.
	GroupMembers int
	// GroupCurrent is the selected node inside the dedicated group.
	GroupCurrent string
	// GroupIsSelector is false when the group exists but is not switchable.
	GroupIsSelector bool
	// VerifyErr is the error from the upstream verification probe, empty when
	// it passed.
	VerifyErr string
}

// Decision is the outcome of Decide.
type Decision struct {
	State State
	// Title is the short status line, e.g. "专用通道正常".
	Title string
	// Detail explains the condition and, when relevant, the single action that
	// fixes it.
	Detail string
	// NeedsScript is true only when the extension script is genuinely absent.
	// The UI uses it to decide whether to offer the copy-script guidance.
	NeedsScript bool
	// Ready is the one field the launch gate consults.
	Ready bool
}

// Decide maps observed facts to the five-way state plus the verify failure.
//
// Order matters and encodes the dependency chain: Clash must run before the
// dedicated entry can exist, the entry must exist before a node can be
// selected, and only a selected node can be verified. Reporting a later stage
// while an earlier one is broken would name the wrong cause.
func Decide(f Facts) Decision {
	if !f.ClashRunning {
		return Decision{
			State:  StateClashDown,
			Title:  "Clash 未运行",
			Detail: "未检测到本机 Clash。请先启动 Clash Verge，ProcCage 不会替你启动或修改它。",
		}
	}
	if !f.EntryAlive {
		return Decision{
			State:       StateNoEntry,
			Title:       "专用入口未建立",
			Detail:      "Clash 正在运行，但没有专用入口。需要在 Clash Verge 的全局扩展脚本里启用 ProcCage 的组与端口。",
			NeedsScript: true,
		}
	}
	if !f.GroupFound {
		return Decision{
			State:       StateConfigError,
			Title:       "配置错误",
			Detail:      "专用入口存在，但读不到专用策略组。请确认扩展脚本已正确合并并刷新。",
			NeedsScript: true,
		}
	}
	if !f.GroupIsSelector {
		return Decision{
			State:  StateConfigError,
			Title:  "配置错误",
			Detail: "专用策略组不是可选组，无法切换节点。请检查扩展脚本中的组类型。",
		}
	}
	if f.GroupMembers == 0 {
		return Decision{
			State:  StateConfigError,
			Title:  "配置错误",
			Detail: "专用策略组存在但没有成员节点。请确认订阅正常或扩展脚本包含节点。",
		}
	}
	if f.GroupCurrent == "" {
		return Decision{
			State:  StateNoNode,
			Title:  "未选择节点",
			Detail: "专用入口已就绪，但还没有选择节点。请在节点列表中选择并应用一个节点。",
		}
	}
	if f.VerifyErr != "" {
		return Decision{
			State:  StateVerifyFailed,
			Title:  "验证失败",
			Detail: fmt.Sprintf("专用入口与节点已就绪，但出口验证未通过：%s", f.VerifyErr),
		}
	}
	return Decision{
		State:  StateReady,
		Title:  "专用通道正常",
		Detail: fmt.Sprintf("专用入口可用，当前节点 %s。", f.GroupCurrent),
		Ready:  true,
	}
}

// GuardState is the protection state reported in the fixed status area. It is
// derived from real backend checks, never from a static asset.
type GuardState string

const (
	// GuardActive means the channel verified and guard rules are in place.
	GuardActive GuardState = "active"
	// GuardBlocking means traffic is being refused on purpose: a conflict, a
	// missing channel, or a paused channel during a node switch.
	GuardBlocking GuardState = "blocking"
	// GuardError means protection could not be confirmed. It is reported as an
	// error rather than as blocking, because claiming "已阻断" without proof is
	// exactly the false green light this build removes.
	GuardError GuardState = "error"
)

// Conflict describes a condition that makes protection impossible without
// touching the user's machine. TUN and system proxy are both hard stops: the
// hook rewrites destinations to loopback, and with TUN or a system proxy in
// force the operating system may route that traffic outside the process, so
// ProcCage cannot prove where it goes. ProcCage never turns these off itself.
type Conflict struct {
	TUN         bool
	SystemProxy bool
}

// Any reports whether a conflict is present.
func (c Conflict) Any() bool { return c.TUN || c.SystemProxy }

// Describe names the conflict for the UI.
func (c Conflict) Describe() string {
	switch {
	case c.TUN && c.SystemProxy:
		return "TUN 与系统代理同时开启"
	case c.TUN:
		return "TUN 模式已开启"
	case c.SystemProxy:
		return "系统代理已开启"
	}
	return ""
}