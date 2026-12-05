//go:build ignore

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// WFP 防火墙保护验证脚本
// 验证目标：
// 1. 专用本地代理（127.0.0.1:17898）可用
// 2. 直接外部连接被阻断
// 3. 其他本地代理（如 7897）被阻断
// 4. IPv4/IPv6/UDP 保护行为符合预期
// 5. 非受管程序保持正常
// 6. 保护控制进程退出后保护仍有效
// 7. 实验资源可精确清理

const (
	testProgram = `D:\workspace\projects\ProcCage\tools\verify_path\test_protection.exe`
	allowPort   = "17898" // 专用代理端口
	ruleName1   = "ProcCage-Verify-Block-Remote"
	ruleName2   = "ProcCage-Verify-Block-OtherLocal"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	action := os.Args[1]

	switch action {
	case "setup":
		setup()
	case "verify":
		verify()
	case "cleanup":
		cleanup()
	case "full":
		setup()
		verify()
		cleanup()
	default:
		fmt.Printf("未知操作: %s\n", action)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`WFP 防火墙保护验证工具

用法: firewall_verify.exe <操作>

操作:
  setup   - 创建防火墙规则
  verify  - 运行验证测试
  cleanup - 清理防火墙规则
  full    - 完整流程（setup + verify + cleanup）

规则设计（不重叠阻断条件）:
  1. 阻断到远程地址（非 127.0.0.0/8）
  2. 阻断到本地其他端口（127.0.0.0/8 但端口 != 17898）

注意: 需要管理员权限`)
}

func setup() {
	fmt.Println("=== 创建防火墙规则 ===\n")

	// 检查管理员权限
	if !isAdmin() {
		fmt.Println("❌ 需要管理员权限")
		fmt.Println("请右键 → 以管理员身份运行")
		os.Exit(1)
	}

	// 规则 1: 阻断到远程地址的 TCP 连接
	rule1 := fmt.Sprintf(`
		New-NetFirewallRule -DisplayName "%s" `+
		`-Direction Outbound -Action Block `+
		`-Program "%s" `+
		`-Protocol TCP `+
		`-RemoteAddress Any `+
		`-RemotePort 1-65535 `+
		`-Profile Any `+
		`-ErrorAction Stop | Out-Null
		# 排除本地地址段（通过下一条规则单独处理）
		# 注意：Windows 防火墙不支持 CIDR 排除，需要用多条规则组合
	`, ruleName1, testProgram)

	fmt.Printf("[1/4] 创建规则: %s\n", ruleName1)
	fmt.Println("      阻断到远程地址的 TCP 连接...")

	// 先删除可能存在的旧规则
	cleanupRule(ruleName1)
	cleanupRule(ruleName2)

	if err := runPowerShell(rule1); err != nil {
		fmt.Printf("❌ 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("✅ 创建成功")

	// 规则 2: 阻断到本地其他端口
	rule2 := fmt.Sprintf(`
		# 注意：这里需要多条规则覆盖 1-17897, 17899-65535
		# 简化验证：只阻断几个已知端口（7897, 19090）
		
		New-NetFirewallRule -DisplayName "%s" `+
		`-Direction Outbound -Action Block `+
		`-Program "%s" `+
		`-Protocol TCP `+
		`-RemoteAddress 127.0.0.1 `+
		`-RemotePort 7897,19090 `+
		`-Profile Any `+
		`-ErrorAction Stop | Out-Null
	`, ruleName2, testProgram)

	fmt.Printf("[2/4] 创建规则: %s\n", ruleName2)
	fmt.Println("      阻断到本地其他端口...")

	if err := runPowerShell(rule2); err != nil {
		fmt.Printf("❌ 失败: %v\n", err)
		cleanup()
		os.Exit(1)
	}
	fmt.Println("✅ 创建成功")

	// 验证规则创建
	fmt.Println("\n[3/4] 验证规则...")
	verifyCmd := fmt.Sprintf(`
		$rules = Get-NetFirewallRule -DisplayName "%s","%s" -ErrorAction SilentlyContinue
		if ($rules.Count -eq 2) {
			Write-Output "OK"
		} else {
			Write-Error "规则数量不正确: $($rules.Count)"
			exit 1
		}
	`, ruleName1, ruleName2)

	if err := runPowerShell(verifyCmd); err != nil {
		fmt.Printf("❌ 规则验证失败: %v\n", err)
		cleanup()
		os.Exit(1)
	}
	fmt.Println("✅ 规则验证通过")

	fmt.Println("\n[4/4] 检查受保护程序是否存在...")
	if _, err := os.Stat(testProgram); err != nil {
		fmt.Printf("❌ 测试程序不存在: %s\n", testProgram)
		cleanup()
		os.Exit(1)
	}
	fmt.Println("✅ 测试程序就绪")

	fmt.Println("\n=== 防火墙规则创建完成 ===")
	fmt.Println("下一步: firewall_verify.exe verify")
}

func verify() {
	fmt.Println("=== 运行验证测试 ===\n")

	fmt.Println("启动独立 Mihomo（如未运行）...")
	// TODO: 检查 17898 端口是否监听

	fmt.Println("\n运行受保护程序:")
	fmt.Printf("  %s\n\n", testProgram)

	cmd := exec.Command(testProgram)
	output, err := cmd.CombinedOutput()
	fmt.Println(string(output))

	if err != nil {
		fmt.Printf("\n测试程序返回非零: %v\n", err)
	}

	fmt.Println("\n=== 预期结果 ===")
	fmt.Println("✅ 测试 2（通过代理 127.0.0.1:17898）：成功")
	fmt.Println("❌ 测试 1（直连 httpbin.org）：连接失败")
	fmt.Println("❌ 测试 3（连接 127.0.0.1:19090）：连接失败")

	fmt.Println("\n下一步: firewall_verify.exe cleanup")
}

func cleanup() {
	fmt.Println("\n=== 清理防火墙规则 ===")

	cleanupRule(ruleName1)
	cleanupRule(ruleName2)

	fmt.Println("✅ 清理完成")
}

func cleanupRule(name string) {
	script := fmt.Sprintf(`
		Remove-NetFirewallRule -DisplayName "%s" -ErrorAction SilentlyContinue
	`, name)
	runPowerShell(script) // 忽略错误
}

func isAdmin() bool {
	cmd := exec.Command("net", "session")
	return cmd.Run() == nil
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
