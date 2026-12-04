package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ProcCage/internal/config"
)

// pbprofile 结构按 ProxyBridge 官方 schema（Windows README V4.0.0）
type Profile struct {
	Version                 string        `json:"Version"`
	IsTrafficLoggingEnabled bool          `json:"IsTrafficLoggingEnabled"`
	ProxyConfigs            []ProxyConfig `json:"ProxyConfigs"`
	ProxyRules              []ProxyRule   `json:"ProxyRules"`
}

type ProxyConfig struct {
	Id       int    `json:"Id"`
	Type     string `json:"Type"`
	Host     string `json:"Host"`
	Port     string `json:"Port"`
	Username string `json:"Username"`
	Password string `json:"Password"`
}

type ProxyRule struct {
	ProcessName       string `json:"ProcessName"`
	TargetHosts       string `json:"TargetHosts"`
	TargetPorts       string `json:"TargetPorts"`
	Protocol          string `json:"Protocol"`
	Action            string `json:"Action"`
	IsEnabled         bool   `json:"IsEnabled"`
	LocalhostViaProxy bool   `json:"LocalhostViaProxy"`
	ProxyConfigId     int    `json:"ProxyConfigId"`
}

// Mode 决定下发什么规则
type Mode string

const (
	ModeOnline  Mode = "online"
	ModeBlocked Mode = "blocked" // offline 与 drift 共用：全量 BLOCK
)

// 通用进程名：目录扫描时排除，避免误伤系统其他程序
var genericExes = map[string]bool{
	"node.exe": true, "python.exe": true, "python3.exe": true,
	"git.exe": true, "cmd.exe": true, "powershell.exe": true,
	"explorer.exe": true, "svchost.exe": true, "updater.exe": true,
	"crashpad_handler.exe": false, // 反重力的辅助进程，保留
}

// RenderProfile 生成 .pbprofile 文件路径
func RenderProfile(dir string, cfg *config.AppConfig, mode Mode) (string, error) {
	p := Profile{
		Version:                 "1.0",
		IsTrafficLoggingEnabled: false,
		ProxyConfigs: []ProxyConfig{
			{Id: 1, Type: "socks5", Host: "127.0.0.1", Port: fmt.Sprintf("%d", cfg.ClashPort)},
		},
		ProxyRules: []ProxyRule{},
	}

	for _, app := range cfg.Apps {
		if !app.Enabled || len(app.Processes) == 0 {
			continue
		}
		procs := joinProcesses(app.Processes)
		if mode == ModeBlocked {
			// 熔断态：TCP+UDP 全 BLOCK，防止回退直连
			p.ProxyRules = append(p.ProxyRules, newRule(procs, "BOTH", "BLOCK"))
			continue
		}
		// 先匹配 IPv6 阻断，避免被前面的 TCP 代理规则覆盖。
		if cfg.BlockIPv6 {
			p.ProxyRules = append(p.ProxyRules, ProxyRule{ProcessName: procs, TargetHosts: "::/0", TargetPorts: "*", Protocol: "BOTH", Action: "BLOCK", IsEnabled: true, ProxyConfigId: 1})
		}
		p.ProxyRules = append(p.ProxyRules, newRule(procs, "TCP", "PROXY"))
		// UDP 清洗
		if cfg.BlockUDP {
			p.ProxyRules = append(p.ProxyRules, newRule(procs, "UDP", "BLOCK"))
		}
	}

	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("proccage-%s.pbprofile", mode)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b, 0644); err != nil {
		return "", err
	}
	return path, nil
}

func newRule(procs, protocol, action string) ProxyRule {
	return ProxyRule{
		ProcessName: procs, TargetHosts: "*", TargetPorts: "*",
		Protocol: protocol, Action: action, IsEnabled: true,
		LocalhostViaProxy: false, ProxyConfigId: 1,
	}
}

// 上限保守处理：文档只对 TargetHosts 写了 8191 字符上限，进程名字段无明确上限，
// 这里按 ≤ 200 个 exe 保护，避免 profile 过大导致 CLI 解析异常
func joinProcesses(procs []string) string {
	seen := map[string]bool{}
	out := []string{}
	for _, p := range procs {
		p = strings.TrimSpace(p)
		if p == "" || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		out = append(out, p)
		if len(out) >= 200 {
			break
		}
	}
	return strings.Join(out, ";")
}

// IsGenericExe 判断是否为应排除的通用进程
func IsGenericExe(name string) bool {
	if v, ok := genericExes[strings.ToLower(name)]; ok {
		return v
	}
	return false
}
