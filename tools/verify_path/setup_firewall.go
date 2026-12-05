//go:build ignore

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("用法: setup_firewall.exe <程序路径>")
		os.Exit(1)
	}

	programPath := os.Args[1]

	// 检查是否有管理员权限
	cmd := exec.Command("net", "session")
	if err := cmd.Run(); err != nil {
		fmt.Println("❌ 需要管理员权限")
		fmt.Println("请右键 → 以管理员身份运行")
		os.Exit(1)
	}

	fmt.Printf("为程序设置防火墙保护: %s\n\n", programPath)

	// 1. 允许到本地代理
	allowRule := fmt.Sprintf(`
		New-NetFirewallRule -DisplayName "ProcCage-Test-Allow-Proxy" `+
		`-Direction Outbound -Action Allow `+
		`-Program "%s" `+
		`-Protocol TCP -RemoteAddress 127.0.0.1 -RemotePort 17898 `+
		`-Profile Any -ErrorAction Stop
	`, programPath)

	fmt.Println("[1/2] 创建允许规则（到本地代理）...")
	if err := runPowerShell(allowRule); err != nil {
		fmt.Printf("❌ 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("✅ 允许规则创建成功")

	// 2. 阻断其他出站
	blockRule := fmt.Sprintf(`
		New-NetFirewallRule -DisplayName "ProcCage-Test-Block-Other" `+
		`-Direction Outbound -Action Block `+
		`-Program "%s" `+
		`-Protocol TCP -Profile Any -ErrorAction Stop
	`, programPath)

	fmt.Println("[2/2] 创建阻断规则（其他连接）...")
	if err := runPowerShell(blockRule); err != nil {
		fmt.Printf("❌ 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("✅ 阻断规则创建成功")

	fmt.Println("\n=== 防火墙保护已启用 ===")
	fmt.Println("测试: 运行目标程序，观察网络行为")
	fmt.Println("\n清理规则:")
	fmt.Printf("  Remove-NetFirewallRule -DisplayName 'ProcCage-Test-Allow-Proxy'\n")
	fmt.Printf("  Remove-NetFirewallRule -DisplayName 'ProcCage-Test-Block-Other'\n")
}

func runPowerShell(script string) error {
	script = strings.TrimSpace(script)
	cmd := exec.Command("powershell", "-NoProfile", "-Command", script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w\n输出: %s", err, string(output))
	}
	return nil
}
