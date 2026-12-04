package control

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// EgressProbe 经 Clash SOCKS5 探测公网出口 IP 与地区。
// 多个服务依次 fallback，避免单一服务挂掉导致误判漂移。
type EgressInfo struct {
	IP     string
	Region string
}

var probeURLs = []string{
	"https://ipinfo.io/json",
	"https://1.1.1.1/cdn-cgi/trace",
}

func ProbeEgress(port int) (*EgressInfo, error) {
	dialer, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", port), nil, proxy.Direct)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Dial:                dialer.Dial,
		TLSHandshakeTimeout: 6 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
	}
	client := &http.Client{Transport: tr, Timeout: 9 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var lastErr error
	for _, url := range probeURLs {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		req.Header.Set("User-Agent", "ProcCage/1.0")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
			continue
		}
		if info := parseProbe(url, string(body)); info != nil && info.IP != "" {
			return info, nil
		}
		lastErr = fmt.Errorf("%s: no ip in response", url)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all probe services failed")
	}
	return nil, lastErr
}

func parseProbe(url, body string) *EgressInfo {
	if strings.Contains(url, "ipinfo.io") {
		// 用轻量解析，避免引入额外依赖；形如 "ip": "1.2.3.4", "country": "JP"
		ip := extractJSONString(body, "ip")
		country := extractJSONString(body, "country")
		return &EgressInfo{IP: ip, Region: country}
	}
	// 1.1.1.1/cdn-cgi/trace: ip=1.2.3.4\nloc=JP\n
	var info EgressInfo
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "ip="):
			info.IP = strings.TrimPrefix(line, "ip=")
		case strings.HasPrefix(line, "loc="):
			info.Region = strings.TrimPrefix(line, "loc=")
		}
	}
	return &info
}

func extractJSONString(body, key string) string {
	needle := `"` + key + `"`
	idx := strings.Index(body, needle)
	if idx < 0 {
		return ""
	}
	idx += len(needle)
	for idx < len(body) && (body[idx] == ' ' || body[idx] == ':') {
		idx++
	}
	if idx >= len(body) || body[idx] != '"' {
		return ""
	}
	idx++
	end := strings.IndexByte(body[idx:], '"')
	if end < 0 {
		return ""
	}
	return body[idx : idx+end]
}
