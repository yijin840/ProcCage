// Package mihomo provides read-only access to a local Mihomo control API.
package mihomo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	case "socks5", "http", "https", "shadowsocks", "shadowsocksr", "vmess", "vless", "trojan", "hysteria", "hysteria2", "tuic", "wireguard", "anytls", "ssh", "snell", "mieru":
		return true
	default:
		return false
	}
}

// ListNodes tries the local named pipe and loopback controller without modifying either.
func ListNodes(cfg LocalConfig) ([]Node, error) {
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
	return nil, errors.New("无法读取本机 Clash 节点；请检查控制接口是否可用")
}

// selectManaged chooses a leaf in a dedicated, explicitly named group. It is not
// used against a live controller until listener ownership has been verified.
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
	// The dedicated group must exist and explicitly contain the selected node.
	req, _ := http.NewRequest(http.MethodGet, c.address+"/proxies/ProcCage", nil)
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("无法读取专用策略组")
	}
	var group struct {
		Type string   `json:"type"`
		All  []string `json:"all"`
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return errors.New("未找到 ProcCage 专用策略组")
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&group)
	resp.Body.Close()
	if err != nil || !strings.EqualFold(group.Type, "Selector") {
		return errors.New("专用策略组不可用")
	}
	member := false
	for _, n := range group.All {
		if n == name {
			member = true
			break
		}
	}
	if !member {
		return errors.New("节点不属于专用策略组")
	}
	body, _ := json.Marshal(map[string]string{"name": name})
	target := c.address + "/proxies/" + url.PathEscape("ProcCage")
	req, _ = http.NewRequest(http.MethodPut, target, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err = c.http.Do(req)
	if err != nil {
		return errors.New("无法切换专用节点")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("Clash 未接受专用节点切换")
	}
	return nil
}
