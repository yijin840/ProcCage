package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// EgressProbe 经 Clash SOCKS5 探测公网出口 IP 与地区。
// 多个服务依次 fallback，避免单一服务挂掉导致误判漂移。
type EgressInfo struct {
	IP       string
	Region   string
	City     string
	Org      string
	Timezone string
	Source   string
}

var probeURLs = []string{
	"https://ipinfo.io/json",
	"https://1.1.1.1/cdn-cgi/trace",
	"https://ifconfig.me/ip",
	"https://icanhazip.com/",
}

func ProbeEgress(port int) (*EgressInfo, error) {
	dialer, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", port), nil, proxy.Direct)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Dial:                  dialer.Dial,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
	}
	if contextDialer, ok := dialer.(proxy.ContextDialer); ok {
		tr.DialContext = contextDialer.DialContext
		tr.Dial = nil
	}
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	defer tr.CloseIdleConnections()

	var lastErr error
	for _, url := range probeURLs {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		req.Header.Set("User-Agent", "ProcCage/1.0")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
			continue
		}
		if info := parseProbe(url, string(body)); info != nil && net.ParseIP(info.IP) != nil {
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
		var data struct {
			IP       string `json:"ip"`
			Country  string `json:"country"`
			City     string `json:"city"`
			Org      string `json:"org"`
			Timezone string `json:"timezone"`
		}
		if json.Unmarshal([]byte(body), &data) != nil {
			return nil
		}
		return &EgressInfo{IP: data.IP, Region: data.Country, City: data.City, Org: data.Org, Timezone: data.Timezone, Source: "IPinfo"}
	}
	if strings.Contains(url, "ifconfig.me") || strings.Contains(url, "icanhazip.com") {
		source := "ifconfig.me"
		if strings.Contains(url, "icanhazip.com") {
			source = "icanhazip.com"
		}
		return &EgressInfo{IP: strings.TrimSpace(body), Source: source}
	}
	// 1.1.1.1/cdn-cgi/trace: ip=1.2.3.4\nloc=JP\n
	info := EgressInfo{Source: "Cloudflare"}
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
