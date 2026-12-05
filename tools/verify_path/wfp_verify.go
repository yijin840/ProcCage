//go:build ignore

// WFP 最小故障保护实验
//
// 只针对 test_protection.exe 建立出站阻断规则。
// 阻断条件（不重叠，不依赖 Allow 覆盖 Block）：
//
//	规则1: IPv4 远程地址 != 127.0.0.1
//	规则2: IPv4 远程地址 == 127.0.0.1 且协议 != TCP
//	规则3: IPv4 远程地址 == 127.0.0.1 且协议 == TCP 且远程端口 != 17898
//	规则4: IPv6 全部出站阻断
//
// 使用固定 GUID、非动态会话、Persistent 规则，进程退出后保护仍有效。
// 支持 setup / verify / cleanup 三阶段。
package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"time"

	"encoding/binary"
	"encoding/hex"
	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
	"strings"
)

const (
	targetExe = `D:\workspace\projects\ProcCage\tools\verify_path\test_protection.exe`
)

// 固定 GUID（专属实验，便于精确清理）
var (
	providerGUID = mustGUID("7a1e0001-9c3d-4f2a-b6e8-000000000001")
	sublayerGUID = mustGUID("7a1e0002-9c3d-4f2a-b6e8-000000000002")
	ruleGUIDs    = []wf.RuleID{
		mustGUID("7a1e0011-9c3d-4f2a-b6e8-000000000011"), // IPv4 remote != loopback
		mustGUID("7a1e0012-9c3d-4f2a-b6e8-000000000012"), // IPv4 loopback proto != TCP
		mustGUID("7a1e0013-9c3d-4f2a-b6e8-000000000013"), // IPv4 loopback TCP port != proxy
		mustGUID("7a1e0014-9c3d-4f2a-b6e8-000000000014"), // IPv6 all block
	}
	loopbackV4 = netip.MustParseAddr("127.0.0.1")
	proxyPort  = 17898
)

func mustGUID(s string) wf.RuleID {
	// GUID: XXXXXXXX-XXXX-XXXX-XXXX-XXXXXXXXXXXX
	hexStr := strings.ReplaceAll(s, "-", "")
	b, err := hex.DecodeString(hexStr)
	if err != nil || len(b) != 16 {
		panic("bad GUID: " + s)
	}
	var g windows.GUID
	g.Data1 = binary.BigEndian.Uint32(b[0:4])
	g.Data2 = binary.BigEndian.Uint16(b[4:6])
	g.Data3 = binary.BigEndian.Uint16(b[6:8])
	copy(g.Data4[:], b[8:16])
	return wf.RuleID(g)
}

func main() {
	if value := os.Getenv("PROCCAGE_VERIFY_PORT"); value != "" {
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			fmt.Fprintln(os.Stderr, "invalid test port")
			os.Exit(2)
		}
		proxyPort = port
	}
	if len(os.Args) < 2 {
		usage()
		return
	}
	switch os.Args[1] {
	case "setup":
		setup()
	case "setup-hold":
		setup()
		fmt.Println("Controller ready for termination test.")
		time.Sleep(2 * time.Minute)
	case "verify":
		verify()
	case "cleanup":
		cleanup()
	default:
		usage()
	}
}

func usage() {
	fmt.Println(`WFP 故障保护实验
用法: wfp_verify.exe <setup|verify|cleanup>
  setup   - 创建持久化 WFP 规则（需管理员）
  verify  - 运行 test_protection.exe 观察结果
  cleanup - 精确删除本实验创建的规则`)
}

func session() (*wf.Session, error) {
	return wf.New(&wf.Options{
		Name:        "ProcCage-Verify",
		Description: "ProcCage WFP 故障保护实验",
		Dynamic:     false, // 关键：持久化，进程退出后保护仍有效
	})
}

func setup() {
	fmt.Println("=== WFP 规则创建 ===")

	if !isAdmin() {
		fmt.Println("FAIL: 需要管理员权限")
		os.Exit(1)
	}

	s, err := session()
	if err != nil {
		fmt.Printf("FAIL: 打开 WFP 会话: %v\n", err)
		os.Exit(1)
	}
	defer s.Close()

	// Provider
	err = s.AddProvider(&wf.Provider{
		ID:          wf.ProviderID(providerGUID),
		Name:        "ProcCage Verify Provider",
		Description: "ProcCage WFP 故障保护实验",
		Persistent:  true,
	})
	if err != nil {
		fmt.Printf("FAIL: 添加 Provider: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("PASS: Provider 创建")

	// Sublayer
	err = s.AddSublayer(&wf.Sublayer{
		ID:          wf.SublayerID(sublayerGUID),
		Provider:    wf.ProviderID(providerGUID),
		Name:        "ProcCage Verify Sublayer",
		Description: "ProcCage WFP 故障保护实验子层",
		Weight:      1,
		Persistent:  true,
	})
	if err != nil {
		fmt.Printf("FAIL: 添加 Sublayer: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("PASS: Sublayer 创建")

	appID, err := wf.AppID(targetExe)
	if err != nil {
		fmt.Printf("FAIL: 计算 AppID: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("AppID: %s (目标: %s)\n", appID, targetExe)

	base := wf.Rule{
		Provider:   wf.ProviderID(providerGUID),
		Sublayer:   wf.SublayerID(sublayerGUID),
		Action:     wf.ActionBlock,
		Persistent: true,
		Conditions: []*wf.Match{{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: appID}},
	}

	rules := []*wf.Rule{
		// 规则1: IPv4 远程地址 != 127.0.0.1
		{
			ID: ruleGUIDs[0], Name: "ProcCage-Verify-IPv4-RemoteNotLoopback",
			Layer: wf.LayerALEAuthConnectV4, Weight: 10,
			Conditions: append(append([]*wf.Match{}, base.Conditions...),
				&wf.Match{Field: wf.FieldIPRemoteAddress, Op: wf.MatchTypeNotEqual, Value: loopbackV4}),
			Provider: base.Provider, Sublayer: base.Sublayer, Action: base.Action, Persistent: base.Persistent,
		},
		// 规则2: IPv4 远程地址 == 127.0.0.1 且协议 != TCP(6)
		{
			ID: ruleGUIDs[1], Name: "ProcCage-Verify-IPv4-LoopbackNonTCP",
			Layer: wf.LayerALEAuthConnectV4, Weight: 10,
			Conditions: append(append([]*wf.Match{}, base.Conditions...),
				&wf.Match{Field: wf.FieldIPRemoteAddress, Op: wf.MatchTypeEqual, Value: loopbackV4},
				&wf.Match{Field: wf.FieldIPProtocol, Op: wf.MatchTypeNotEqual, Value: uint8(6)}),
			Provider: base.Provider, Sublayer: base.Sublayer, Action: base.Action, Persistent: base.Persistent,
		},
		// 规则3: IPv4 远程地址 == 127.0.0.1, 协议 == TCP, 端口 != 17898
		{
			ID: ruleGUIDs[2], Name: "ProcCage-Verify-IPv4-LoopbackOtherPort",
			Layer: wf.LayerALEAuthConnectV4, Weight: 10,
			Conditions: append(append([]*wf.Match{}, base.Conditions...),
				&wf.Match{Field: wf.FieldIPRemoteAddress, Op: wf.MatchTypeEqual, Value: loopbackV4},
				&wf.Match{Field: wf.FieldIPProtocol, Op: wf.MatchTypeEqual, Value: uint8(6)},
				&wf.Match{Field: wf.FieldIPRemotePort, Op: wf.MatchTypeNotEqual, Value: uint16(proxyPort)}),
			Provider: base.Provider, Sublayer: base.Sublayer, Action: base.Action, Persistent: base.Persistent,
		},
		// 规则4: IPv6 全部出站阻断
		{
			ID: ruleGUIDs[3], Name: "ProcCage-Verify-IPv6-AllBlock",
			Layer: wf.LayerALEAuthConnectV6, Weight: 10,
			Conditions: []*wf.Match{{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: appID}},
			Provider:   base.Provider, Sublayer: base.Sublayer, Action: base.Action, Persistent: base.Persistent,
		},
	}

	for _, r := range rules {
		if err := s.AddRule(r); err != nil {
			fmt.Printf("FAIL: 添加规则 %s: %v\n", r.Name, err)
			os.Exit(1)
		}
		fmt.Printf("PASS: 规则 %s\n", r.Name)
	}
	fmt.Println("\n=== 规则创建完成（持久化，进程退出后仍有效） ===")
}

func verify() {
	fmt.Println("=== 验证 ===")

	// 确认独立代理在用
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), 2*time.Second)
	if err != nil {
		fmt.Printf("FAIL: 专用代理不可达 127.0.0.1:%d: %v\n", proxyPort, err)
		return
	}
	conn.Close()
	fmt.Printf("PASS: 专用代理可达 127.0.0.1:%d\n", proxyPort)

	// 运行受保护程序
	cmd := exec.Command(targetExe)
	out, _ := cmd.CombinedOutput()
	fmt.Println(string(out))
}

func cleanup() {
	fmt.Println("=== 清理 ===")
	s, err := session()
	if err != nil {
		fmt.Printf("FAIL: 打开 WFP 会话: %v\n", err)
		os.Exit(1)
	}
	defer s.Close()
	if err := cleanupRules(s); err != nil {
		fmt.Printf("FAIL: 清理失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("PASS: 规则/子层/Provider 已删除")
}

func cleanupRules(s *wf.Session) error {
	rules, err := s.Rules()
	if err != nil {
		return err
	}
	for _, rule := range rules {
		for _, id := range ruleGUIDs {
			if rule.ID == id {
				if err := s.DeleteRule(id); err != nil {
					return err
				}
			}
		}
	}
	sublayers, err := s.Sublayers()
	if err != nil {
		return err
	}
	for _, sublayer := range sublayers {
		if sublayer.ID == wf.SublayerID(sublayerGUID) {
			if err := s.DeleteSublayer(sublayer.ID); err != nil {
				return err
			}
		}
	}
	providers, err := s.Providers()
	if err != nil {
		return err
	}
	for _, provider := range providers {
		if provider.ID == wf.ProviderID(providerGUID) {
			if err := s.DeleteProvider(provider.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func isAdmin() bool {
	return exec.Command("net", "session").Run() == nil
}
