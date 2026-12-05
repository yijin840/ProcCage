package channel

// IssueKind identifies one condition that prevents protection.
type IssueKind string

const (
	// IssueConflict is a TUN or system-proxy conflict. It ranks first because it
	// is the condition the user must resolve before anything else can be
	// verified: while TUN rewrites routes at the system level, no amount of
	// channel configuration can prove where managed traffic goes.
	IssueConflict IssueKind = "conflict"
	// IssueClashDown means no Clash core is reachable.
	IssueClashDown IssueKind = "clash_down"
	// IssueNoEntry means the dedicated listener is absent.
	IssueNoEntry IssueKind = "no_entry"
	// IssueConfigError means the dedicated group exists but is unusable.
	IssueConfigError IssueKind = "config_error"
	// IssueNoNode means the entry works but no node is selected.
	IssueNoNode IssueKind = "no_node"
	// IssueVerifyFailed means a channel reported up but verification failed.
	IssueVerifyFailed IssueKind = "verify_failed"
)

// Issue is one actionable problem, ordered by how much it blocks everything
// else. Presenting them as a list is what stops the title and the body from
// disagreeing: the headline is always Issue[0], and the rest are named beneath
// it instead of being overwritten.
type Issue struct {
	// The JSON names are part of the frontend contract: the UI reads i.title and
	// i.detail directly. Without explicit tags the encoder emits Go field names
	// ("Title"), and every issue renders as an empty line - a failure that no
	// compile error catches.
	Kind        IssueKind `json:"kind"`
	Title       string    `json:"title"`
	Detail      string    `json:"detail"`
	NeedsScript bool      `json:"needsScript"`
}

// Issues builds the ordered problem list from observed facts.
//
// Both a conflict and a missing entry can be true at once, and that combination
// is exactly what used to produce a headline of "environment conflict" above a
// body of "no dedicated entry". Ordering them and rendering the remainder as
// secondary lines keeps the copy consistent without hiding either fact.
func Issues(c Conflict, dec Decision) []Issue {
	var out []Issue
	if c.Any() {
		out = append(out, Issue{
			Kind:   IssueConflict,
			Title:  "环境冲突",
			Detail: c.Describe() + "。ProcCage 不会替你关闭它；请先关闭后重新验证。",
		})
	}
	switch dec.State {
	case StateClashDown:
		out = append(out, Issue{
			Kind:   IssueClashDown,
			Title:  "Clash 未运行",
			Detail: "未检测到本机 Clash。请先启动 Clash Verge。",
		})
	case StateNoEntry:
		out = append(out, Issue{
			Kind:        IssueNoEntry,
			Title:       "专用入口未建立",
			Detail:      "Clash 正在运行，但没有专用入口。需要启用 ProcCage 的扩展脚本。",
			NeedsScript: true,
		})
	case StateConfigError:
		out = append(out, Issue{
			Kind:        IssueConfigError,
			Title:       "配置错误",
			Detail:      "专用入口存在，但策略组不可用。请检查扩展脚本并刷新。",
			NeedsScript: c.Any() == false && dec.NeedsScript,
		})
	case StateNoNode:
		out = append(out, Issue{
			Kind:   IssueNoNode,
			Title:  "未选择节点",
			Detail: "专用入口已就绪，但还没有选择节点。请选择一个节点并应用。",
		})
	case StateVerifyFailed:
		out = append(out, Issue{
			Kind:   IssueVerifyFailed,
			Title:  "验证失败",
			Detail: dec.Detail,
		})
	}
	return out
}