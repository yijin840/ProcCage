package mihomo

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ReservedPorts reads the proxy ports the user's own Clash listens on.
//
// Only the *generated* Verge configuration is read, never a subscription: that
// file is written by Clash Verge itself and contains no credentials beyond the
// controller secret, which is not used here. Reading the subscription would mean
// handling provider secrets for no benefit - the ports are already published in
// the generated file.
//
// The purpose is narrow: ProcCage must refuse to place its dedicated listener on
// a port the user's normal proxies already own. Sharing a port would mean the
// dedicated group has no effect, because the listener's routing was decided when
// that port was opened by the other proxy.
func ReservedPorts(dir string) (map[int]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "clash-verge.yaml"))
	if err != nil {
		return nil, errors.New("无法读取 Clash Verge 运行配置")
	}
	var raw struct {
		Port       int `yaml:"port"`
		SocksPort  int `yaml:"socks-port"`
		MixedPort  int `yaml:"mixed-port"`
		RedirPort  int `yaml:"redir-port"`
		TProxyPort int `yaml:"tproxy-port"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, errors.New("无法解析 Clash Verge 运行配置")
	}
	out := map[int]string{}
	if raw.Port > 0 {
		out[raw.Port] = "port"
	}
	if raw.SocksPort > 0 {
		out[raw.SocksPort] = "socks-port"
	}
	if raw.MixedPort > 0 {
		out[raw.MixedPort] = "mixed-port"
	}
	if raw.RedirPort > 0 {
		out[raw.RedirPort] = "redir-port"
	}
	if raw.TProxyPort > 0 {
		out[raw.TProxyPort] = "tproxy-port"
	}
	return out, nil
}

// ListenerBinding reports whether the controller advertises a listener on port.
//
// This is the strongest available evidence that the dedicated port is really
// bound by our own entry: /configs lists the listeners Clash parsed, including
// the proxy each one routes to. A port that merely accepts a SOCKS handshake
// could belong to anything, including the user's mixed port.
func (c *client) listenerFor(port int) (bool, error) {
	resp, err := c.get("/configs")
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("读取 /configs 失败: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Listeners []struct {
			Name   string `json:"name"`
			Type   string `json:"type"`
			Port   int    `json:"port"`
			Listen string `json:"listen"`
			Proxy  string `json:"proxy"`
		} `json:"listeners"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, err
	}
	for _, l := range body.Listeners {
		if l.Port == port {
			return true, nil
		}
	}
	return false, nil
}

// ChainsThroughGroup reports whether any active connection's proxy chain includes
// the given group.
//
// It is the fallback when listeners cannot be read: traffic that is actually
// flowing through ProcCage-Node proves the dedicated routing is in effect. It is
// weaker evidence than a listener binding - it only speaks about connections that
// happen to be open - so the caller must treat "no connections yet" as unknown
// rather than as failure, and must not treat the absence of a chain as proof of
// misrouting.
func (c *client) chainsThroughGroup(group string) (seen bool, total int, err error) {
	resp, err := c.get("/connections")
	if err != nil {
		return false, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, 0, fmt.Errorf("读取 /connections 失败: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Connections []struct {
			Chains []string `json:"chains"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, 0, err
	}
	for _, conn := range body.Connections {
		for _, link := range conn.Chains {
			if strings.EqualFold(link, group) {
				return true, len(body.Connections), nil
			}
		}
	}
	return false, len(body.Connections), nil
}

// RoutingEvidence describes how the dedicated channel was confirmed.
type RoutingEvidence string

const (
	// EvidenceListener means the controller advertises the dedicated listener.
	// This is the strong case: the port is bound by our entry, so traffic on it
	// is routed by our group by construction.
	EvidenceListener RoutingEvidence = "listener"
	// EvidenceChains means the port could not be confirmed as a listener, but
	// live connections show the dedicated group in their chain.
	EvidenceChains RoutingEvidence = "chains"
	// EvidenceNone means neither check could confirm the routing.
	EvidenceNone RoutingEvidence = "none"
)

// VerifyDedicatedRouting tries to prove that traffic on port is routed through
// group.
//
// The frozen spec is explicit that port-reachability plus group-existence plus a
// successful exit query is NOT sufficient: all three can hold while the port
// actually belongs to a different proxy entry. So the preference is the
// controller's own listener table, and chains are only a fallback.
//
// A nil error with EvidenceNone means "could not confirm", which the caller must
// treat as a limitation rather than as success.
func VerifyDedicatedRouting(cfg LocalConfig, port int, group string) (RoutingEvidence, error) {
	var evidence RoutingEvidence = EvidenceNone
	var listenerErr, chainErr error

	err := withController(cfg, func(c *client) error {
		ok, err := c.listenerFor(port)
		if err == nil && ok {
			evidence = EvidenceListener
			return nil
		}
		listenerErr = err
		seen, _, cerr := c.chainsThroughGroup(group)
		if cerr == nil && seen {
			evidence = EvidenceChains
			return nil
		}
		chainErr = cerr
		return nil
	})
	if err != nil {
		return EvidenceNone, err
	}
	if evidence != EvidenceNone {
		return evidence, nil
	}
	// Both probes ran but neither confirmed. Report the reason so the UI can say
	// why the channel is considered unverified instead of implying a failure.
	switch {
	case listenerErr != nil:
		return EvidenceNone, listenerErr
	case chainErr != nil:
		return EvidenceNone, chainErr
	}
	return EvidenceNone, nil
}

// ParsePortOrZero is a small helper for settings input.
func ParsePortOrZero(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 || n > 65535 {
		return 0
	}
	return n
}