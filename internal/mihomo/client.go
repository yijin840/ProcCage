// Package mihomo provides read-only access to a local Mihomo control API.
package mihomo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"gopkg.in/yaml.v3"
)

type LocalConfig struct {
	Controller string `yaml:"external-controller"`
	Pipe       string `yaml:"external-controller-pipe"`
	Secret     string `yaml:"secret"`
	MixedPort  int    `yaml:"mixed-port"`
	Port       int    `yaml:"port"`
	SocksPort  int    `yaml:"socks-port"`

	// Manual marks a controller the user typed in because automatic discovery
	// did not find one. Only then are Controller/Secret taken as authoritative
	// instead of being treated as a hint read from the Verge config file.
	Manual bool `yaml:"-"`
	// SourceDir is the local Verge data directory. It is used for a read-only
	// static-node fallback when a service-owned pipe cannot be verified.
	SourceDir string `yaml:"-"`
}

// ProxyPort returns the daily Clash proxy listener port configured in Verge,
// strictly separate from the controller API address.
func (c LocalConfig) ProxyPort() int {
	if c.MixedPort > 0 && c.MixedPort <= 65535 {
		return c.MixedPort
	}
	if c.Port > 0 && c.Port <= 65535 {
		return c.Port
	}
	if c.SocksPort > 0 && c.SocksPort <= 65535 {
		return c.SocksPort
	}
	return 0
}

// Resolve builds the controller config to use. In automatic mode it reads the
// running Clash Verge configuration and ignores any manual fields. In manual
// mode the user's values win, but a blank address still falls back to reading
// the file, so a partial manual entry does not disable discovery entirely.
func Resolve(dir string, manual bool, addr, secret string) (LocalConfig, error) {
	if manual {
		cfg := LocalConfig{Controller: strings.TrimSpace(addr), Secret: secret, Manual: true}
		if cfg.Controller == "" {
			// Nothing usable was typed; discovery is still better than refusing.
			fileCfg, err := LoadVergeConfig(dir)
			if err != nil {
				return LocalConfig{}, err
			}
			fileCfg.Manual = true
			return fileCfg, nil
		}
		if _, err := localTCP(cfg.Controller); err != nil {
			return LocalConfig{}, err
		}
		return cfg, nil
	}
	return LoadVergeConfig(dir)
}

type Node struct {
	Name string `json:"name"`
	Type string `json:"type"`
}
type client struct {
	http    *http.Client
	address string
	secret  string
}

// LoadVergeConfig reads the local effective configuration. Never log this structure:
// the file also contains credentials and proxy subscriptions.
func LoadVergeConfig(dir string) (LocalConfig, error) {
	var cfg LocalConfig
	data, err := os.ReadFile(filepath.Join(dir, "clash-verge.yaml"))
	if err != nil {
		return cfg, errors.New("无法读取 Clash Verge 运行配置")
	}
	if err = yaml.Unmarshal(data, &cfg); err != nil {
		return LocalConfig{}, errors.New("无法解析 Clash Verge 运行配置")
	}
	cfg.SourceDir = dir
	return cfg, nil
}
func localTCP(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", errors.New("Clash 控制地址无效")
	}
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return "", errors.New("仅允许连接本机 Clash 控制接口")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("Clash 控制端口无效")
	}
	// Pin localhost to loopback instead of allowing system DNS to resolve it elsewhere.
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}
func tcpClient(address, secret string) (*client, error) {
	endpoint, err := localTCP(address)
	if err != nil {
		return nil, err
	}
	return &client{http: &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("禁止控制接口重定向") }}, address: endpoint, secret: secret}, nil
}
func pipeClient(path, secret string) (*client, error) {
	if !strings.HasPrefix(strings.ToLower(path), `\\.\pipe\`) {
		return nil, errors.New("Clash 控制管道地址无效")
	}
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return winio.DialPipeContext(ctx, path) }}
	return &client{http: &http.Client{Timeout: 3 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("禁止控制接口重定向") }}, address: "http://localhost", secret: secret}, nil
}

// verifiedPipeClient checks the pipe server's executable on every connection.
// Credentials are never sent to a pipe belonging to another process.
func verifiedPipeClient(path, secret string) (*client, error) {
	c, err := pipeClient(path, secret)
	if err != nil {
		return nil, err
	}
	transport := c.http.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := winio.DialPipeContext(ctx, path)
		if err != nil {
			return nil, err
		}
		fd, ok := conn.(interface{ Fd() uintptr })
		if !ok {
			conn.Close()
			return nil, errors.New("无法验证控制管道")
		}
		var pid uint32
		if err = windows.GetNamedPipeServerProcessId(windows.Handle(fd.Fd()), &pid); err != nil {
			conn.Close()
			return nil, errors.New("无法验证控制进程")
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			conn.Close()
			return nil, errors.New("无法读取控制进程")
		}
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		err = windows.QueryFullProcessImageName(process, 0, &buf[0], &n)
		windows.CloseHandle(process)
		if err != nil || !trustedVergeCore(windows.UTF16ToString(buf[:n])) {
			conn.Close()
			return nil, errors.New("控制管道不属于 Mihomo")
		}
		return conn, nil
	}
	return c, nil
}

// Only trust a Verge core next to the running Verge executable. A random local
// process named mihomo.exe must never receive the user's control secret.
func sameInstallDir(core, verge string) bool {
	name := strings.ToLower(filepath.Base(core))
	if name != "verge-mihomo.exe" && name != "verge-mihomo-alpha.exe" {
		return false
	}
	if !strings.EqualFold(filepath.Base(verge), "clash-verge.exe") {
		return false
	}
	return strings.EqualFold(filepath.Clean(filepath.Dir(core)), filepath.Clean(filepath.Dir(verge)))
}
func sameKnownCore(core, verge string) bool {
	if sameInstallDir(core, verge) {
		return true
	}
	name := strings.ToLower(filepath.Base(core))
	if name != "verge-mihomo.exe" && name != "verge-mihomo-alpha.exe" {
		return false
	}
	if !strings.EqualFold(filepath.Base(verge), "clash-verge.exe") {
		return false
	}
	hashFile := func(path string) ([32]byte, error) {
		var zero [32]byte
		f, err := os.Open(path)
		if err != nil {
			return zero, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err = io.Copy(h, f); err != nil {
			return zero, err
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		return sum, nil
	}
	a, err := hashFile(core)
	if err != nil {
		return false
	}
	b, err := hashFile(filepath.Join(filepath.Dir(verge), filepath.Base(core)))
	return err == nil && a == b
}
func trustedVergeCore(core string) bool {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "clash-verge.exe") {
			continue
		}
		handle, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if e != nil {
			continue
		}
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		e = windows.QueryFullProcessImageName(handle, 0, &buf[0], &n)
		windows.CloseHandle(handle)
		if e == nil && sameKnownCore(core, windows.UTF16ToString(buf[:n])) {
			return true
		}
	}
	return false
}
func discoveredPipes() []string {
	entries, err := os.ReadDir(`\\.\pipe\`)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		n := strings.ToLower(entry.Name())
		if strings.Contains(n, "clash") || strings.Contains(n, "mihomo") {
			out = append(out, `\\.\pipe\`+entry.Name())
		}
	}
	return out
}
func (c *client) list() ([]Node, error) {
	req, err := http.NewRequest(http.MethodGet, c.address+"/proxies", nil)
	if err != nil {
		return nil, errors.New("无法创建节点查询")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("无法连接 Clash 控制接口")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Clash 控制接口拒绝节点查询")
	}
	var payload struct {
		Proxies map[string]struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"proxies"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, errors.New("Clash 返回的节点数据无效")
	}
	out := make([]Node, 0, len(payload.Proxies))
	for key, p := range payload.Proxies {
		if p.Name == "" {
			p.Name = key
		}
		if usable(p.Type) {
			out = append(out, Node{Name: p.Name, Type: p.Type})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Only concrete proxy protocols are selectable. Unknown/internal policy types
// must not be offered as nodes because they may route directly or change later.
func usable(typ string) bool {
	switch strings.ToLower(typ) {
	case "socks5", "http", "https", "ss", "ssr", "shadowsocks", "shadowsocksr", "vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "wireguard", "anytls", "ssh", "snell", "mieru":
		return true
	default:
		return false
	}
}

// ListNodes tries the local named pipe and loopback controller without modifying either.
func ListNodes(cfg LocalConfig) ([]Node, error) {
	// The dedicated core reads this same file. The controller's flat list
	// loses the relationship between visible routes and private pool members.
	if !cfg.Manual && cfg.SourceDir != "" {
		if data, err := os.ReadFile(filepath.Join(cfg.SourceDir, "clash-verge.yaml")); err == nil {
			nodes, err := StaticNodes(data)
			if err != nil {
				return nil, err
			}
			if len(nodes) > 0 && nodes[0].Type == "Fallback" {
				return nodes, nil
			}
		}
	}
	// In manual mode the address the user supplied is tried first and only
	// then the discovered pipes. Doing it the other way round would silently
	// ignore the manual entry whenever a pipe happened to exist, which is the
	// exact situation manual mode is meant to solve.
	if cfg.Manual && cfg.Controller != "" {
		if c, err := tcpClient(cfg.Controller, cfg.Secret); err == nil {
			if nodes, err := c.list(); err == nil {
				return nodes, nil
			}
		}
	}
	candidates := append([]string{}, discoveredPipes()...)
	if cfg.Pipe != "" {
		candidates = append(candidates, cfg.Pipe)
	}
	seen := map[string]bool{}
	for _, path := range candidates {
		if seen[path] {
			continue
		}
		seen[path] = true
		if c, err := verifiedPipeClient(path, cfg.Secret); err == nil {
			if nodes, err := c.list(); err == nil {
				return nodes, nil
			}
		}
	}
	// A configured loopback TCP controller is explicitly selected by the local user.
	if cfg.Controller != "" {
		if c, err := tcpClient(cfg.Controller, cfg.Secret); err == nil {
			if nodes, err := c.list(); err == nil {
				return nodes, nil
			}
		}
	}
	if !cfg.Manual && cfg.SourceDir != "" {
		if data, err := os.ReadFile(filepath.Join(cfg.SourceDir, "clash-verge.yaml")); err == nil {
			if nodes, err := StaticNodes(data); err == nil && len(nodes) > 0 {
				return nodes, nil
			}
		}
	}
	return nil, errors.New("无法读取本机 Clash 节点；请检查控制接口是否可用")
}

// Group describes the dedicated ProcCage proxy group as reported by Clash.
type Group struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Current string   `json:"current"`
	All     []string `json:"all"`
}

// managedGroup reads the dedicated group. Every operation in this file is
// scoped to GroupName: the user's own groups are never selected or modified,
// which is what keeps ProcCage from disturbing an existing setup.
func (c *client) managedGroup() (*Group, error) {
	req, err := http.NewRequest(http.MethodGet, c.address+"/proxies/"+url.PathEscape(GroupName), nil)
	if err != nil {
		return nil, errors.New("无法构造请求")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("无法读取专用策略组")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("未找到专用策略组 %s，请先启用 Clash Verge 扩展脚本", GroupName)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("专用策略组不可用")
	}
	var g Group
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&g); err != nil {
		return nil, errors.New("专用策略组格式无效")
	}
	if !strings.EqualFold(g.Type, "Selector") {
		return nil, fmt.Errorf("%s 不是可选组，无法切换", GroupName)
	}
	return &g, nil
}

// selectManaged chooses a leaf inside the dedicated group only.
func (c *client) selectManaged(name string) error {
	nodes, err := c.list()
	if err != nil {
		return err
	}
	allowed := false
	for _, node := range nodes {
		if node.Name == name {
			allowed = true
			break
		}
	}
	if !allowed {
		return errors.New("目标节点不可用或不是独立节点")
	}

	// The node must be a declared member of the dedicated group. Checking the
	// group contents rather than the global node list is what prevents a call
	// from selecting something outside ProcCage's scope.
	group, err := c.managedGroup()
	if err != nil {
		return err
	}
	member := false
	for _, n := range group.All {
		if n == name {
			member = true
			break
		}
	}
	if !member {
		return fmt.Errorf("节点不属于 %s 组", GroupName)
	}

	body, _ := json.Marshal(map[string]string{"name": name})
	target := c.address + "/proxies/" + url.PathEscape(GroupName)
	req, _ := http.NewRequest(http.MethodPut, target, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("无法切换专用节点")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("Clash 未接受专用节点切换")
	}
	return nil
}

// withController runs fn against the first controller that responds. The named
// pipe is preferred and verified; a loopback controller is only used when the
// local user configured one explicitly.
func withController(cfg LocalConfig, fn func(*client) error) error {
	if cfg.Manual && cfg.Controller != "" {
		c, err := tcpClient(cfg.Controller, cfg.Secret)
		if err != nil {
			return err
		}
		return fn(c)
	}
	candidates := append([]string{}, discoveredPipes()...)
	if cfg.Pipe != "" {
		candidates = append(candidates, cfg.Pipe)
	}
	seen := map[string]bool{}
	var lastErr error
	for _, path := range candidates {
		if seen[path] {
			continue
		}
		seen[path] = true
		c, err := verifiedPipeClient(path, cfg.Secret)
		if err != nil {
			lastErr = err
			continue
		}
		if err := fn(c); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	if cfg.Controller != "" {
		if c, err := tcpClient(cfg.Controller, cfg.Secret); err == nil {
			if err := fn(c); err == nil {
				return nil
			} else {
				lastErr = err
			}
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("无法连接本机 Clash 控制接口")
	}
	return lastErr
}

// ManagedGroup returns the dedicated group, including its members and the
// currently selected node.
func ManagedGroup(cfg LocalConfig) (*Group, error) {
	var out *Group
	err := withController(cfg, func(c *client) error {
		g, err := c.managedGroup()
		if err != nil {
			return err
		}
		out = g
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SelectNode switches the dedicated group to the named node. It refuses any
// node that is not a member of that group, so the user's own selection in other
// groups is untouched.
func SelectNode(cfg LocalConfig, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("未指定节点")
	}
	return withController(cfg, func(c *client) error {
		return c.selectManaged(name)
	})
}
