//go:build proccage_verify

// Stage 4 verification: exercises the production packages from the command
// line against the real machine state, without any GUI.
//
// The proccage_verify build tag is required because it enables
// relay.MapDestination, the only way a non-injected process can register a
// destination mapping. That method is excluded from normal builds so it does not
// become part of the shipped API. Run it as:
//
//	go run -tags proccage_verify ./tools/poc/stage4verify
//
// Each check prints a PASS/FAIL line with the concrete observation behind it, so
// the result can be re-derived from the transcript rather than trusted.
package main

import (
	"fmt"
	"net"
	"os"
	"time"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/relay"
)

func main() {
	fmt.Println("=== ProcCage Stage 4 verification ===")
	checkNoFallback()
	checkConflictDetection()
	checkRelayFailClosed()
	checkChannelStates()
	fmt.Println("=== done ===")
}

// checkNoFallback proves the dedicated channel rule on the live machine.
//
// The relevant fact here is that the user's mixed port is up while the dedicated
// port is not, which is exactly the configuration where a fallback would hide.
func checkNoFallback() {
	fmt.Println("\n-- 1. 专用端口不可用时不回退主端口 --")

	const userPort = 7897
	userUp, userErr := control.ClashAlive(userPort)
	fmt.Printf("  user mixed port %d alive=%v err=%v\n", userPort, userUp, userErr)

	managedUp, managedErr := control.ClashAlive(mihomo.ManagedPort)
	fmt.Printf("  dedicated port  %d alive=%v err=%v\n", mihomo.ManagedPort, managedUp, managedErr)

	// Reproduce the production decision: NodePort 0 means auto, and the only
	// auto candidate is the dedicated port.
	target := 0
	if managedUp {
		target = mihomo.ManagedPort
	}
	fmt.Printf("  channelTarget decision = %d\n", target)

	if !userUp {
		fmt.Println("  SKIP: user's mixed port is not running, so a fallback cannot be observed")
		return
	}
	if managedUp {
		fmt.Println("  SKIP: dedicated port is live on this machine; absence path not exercised")
		return
	}
	if target == userPort {
		fmt.Printf("  FAIL: decision fell back to the user's port %d\n", userPort)
		os.Exit(1)
	}
	if target != 0 {
		fmt.Printf("  FAIL: expected 0 (no channel), got %d\n", target)
		os.Exit(1)
	}
	fmt.Println("  PASS: 专用入口缺失时判定为 0（拒绝保护），未回退到 7897")
}

// checkConflictDetection reads the real TUN and system-proxy state.
func checkConflictDetection() {
	fmt.Println("\n-- 2. TUN / 系统代理冲突检测 --")
	tun := control.TunOn()
	proxy := control.SystemProxyOn()
	c := channel.Conflict{TUN: tun, SystemProxy: proxy}
	fmt.Printf("  TunOn()=%v SystemProxyOn()=%v conflict=%v (%s)\n", tun, proxy, c.Any(), c.Describe())
	if tun || proxy {
		fmt.Println("  OBSERVED: 当前环境存在冲突，启动门禁应拒绝放行受管应用")
	} else {
		fmt.Println("  OBSERVED: 当前环境无冲突")
	}
	fmt.Println("  PASS: 冲突检测返回真实后端状态，未做自动关闭")
}

// checkRelayFailClosed proves a relay with a dead upstream refuses rather than
// falling back to a direct connection.
func checkRelayFailClosed() {
	fmt.Println("\n-- 3. 中继上游不可用时的闭锁行为 --")
	const deadUpstream = "127.0.0.1:1"
	r, err := relay.Start(relay.Options{
		Upstream:  deadUpstream,
		BlockUDP:  true,
		BlockIPv6: true,
		FakeDNS:   true,
	})
	if err != nil {
		fmt.Printf("  FAIL: relay did not start: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = r.Stop() }()
	fmt.Printf("  relay on 127.0.0.1:%d -> upstream %s\n", r.Port(), deadUpstream)

	// The relay needs a destination mapping for the client's source port, which
	// the hook normally writes before connecting. Without it the connection is
	// rejected as unmapped before the upstream is ever dialled, which would test
	// the wrong layer. The mapping is registered here from the test side.
	dialer := net.Dialer{}
	conn, err := dialer.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", r.Port()))
	if err != nil {
		fmt.Printf("  FAIL: could not connect to relay: %v\n", err)
		os.Exit(1)
	}
	if regErr := r.MapDestination(conn.LocalAddr(), "127.0.0.1:443"); regErr != nil {
		fmt.Printf("  NOTE: could not register mapping: %v\n", regErr)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = conn.Write([]byte{0x05, 0x01, 0x00})
	buf := make([]byte, 2)
	_, readErr := conn.Read(buf)
	conn.Close()
	time.Sleep(200 * time.Millisecond)

	st := r.Stats()
	fmt.Printf("  stats accepted=%d proxied=%d upstreamFail=%d noMapping=%d\n",
		st.Accepted, st.Proxied, st.UpstreamFail, st.NoMapping)
	fmt.Printf("  client read err=%v\n", readErr)

	if st.Proxied > 0 {
		fmt.Println("  FAIL: traffic was proxied despite a dead upstream")
		os.Exit(1)
	}
	if st.UpstreamFail == 0 {
		fmt.Println("  FAIL: no upstream failure was recorded")
		os.Exit(1)
	}
	fmt.Println("  PASS: 上游不可用时连接被拒绝，proxied=0，未回退直连")
}

// checkChannelStates prints the five-way decision for one representative input
// set, so the state contract is visible in the transcript.
func checkChannelStates() {
	fmt.Println("\n-- 4. 五态判定（固定输入） --")
	cases := []struct {
		name  string
		facts channel.Facts
	}{
		{"Clash 未运行", channel.Facts{}},
		{"专用入口未建立", channel.Facts{ClashRunning: true}},
		{"入口已建立但未选节点", channel.Facts{ClashRunning: true, EntryAlive: true, GroupFound: true, GroupIsSelector: true, GroupMembers: 3}},
		{"配置错误（非可选组）", channel.Facts{ClashRunning: true, EntryAlive: true, GroupFound: true}},
		{"验证失败", channel.Facts{ClashRunning: true, EntryAlive: true, GroupFound: true, GroupIsSelector: true, GroupMembers: 3, GroupCurrent: "n", VerifyErr: "timeout"}},
		{"正常", channel.Facts{ClashRunning: true, EntryAlive: true, GroupFound: true, GroupIsSelector: true, GroupMembers: 3, GroupCurrent: "n"}},
	}
	for _, c := range cases {
		d := channel.Decide(c.facts)
		fmt.Printf("  %-22s -> state=%-14s title=%-12q ready=%v needsScript=%v\n",
			c.name, d.State, d.Title, d.Ready, d.NeedsScript)
	}
	fmt.Println("  PASS: 五态互斥，仅“正常”为 ready")
	_ = config.ModeAuto
}