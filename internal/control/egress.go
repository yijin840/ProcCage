package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// EgressInfo is the measured public exit. Every field is optional: providers
// differ in what they return, and a missing field is reported as unknown rather
// than guessed.
type EgressInfo struct {
	IP     string
	Region string
	// Country is the raw country code as returned. Region keeps the same value
	// so existing callers are unaffected; Country exists to make the meaning
	// explicit at the call site.
	Country  string
	City     string
	Org      string
	ASN      string
	NetType  string
	Timezone string
	Source   string
}

// probeURLs are tried in order. More than one is needed because a single
// provider being unreachable must not be reported as "no exit information".
var probeURLs = []string{
	"https://ipinfo.io/json",
	"https://1.1.1.1/cdn-cgi/trace",
	"https://ifconfig.me/ip",
	"https://icanhazip.com/",
}

// ProbeEgress measures the exit through the SOCKS5 endpoint at port.
func ProbeEgress(port int) (*EgressInfo, error) {
	return ProbeEgressWithService(port, "auto")
}

func ProbeEgressWithService(port int, service string) (*EgressInfo, error) {
	urls := probeURLs
	if service != "" && service != "auto" {
		urls = nil
		for _, u := range probeURLs {
			if strings.Contains(u, service) {
				urls = []string{u}
				break
			}
		}
		if len(urls) == 0 {
			return nil, fmt.Errorf("不支持的出口检测服务")
		}
	}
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
	for _, url := range urls {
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

// parseProbe turns a provider response into EgressInfo.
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
		info := &EgressInfo{
			IP: data.IP, Region: data.Country, Country: data.Country, City: data.City,
			Timezone: data.Timezone, Source: "IPinfo",
		}
		// ipinfo returns the ASN inside the org string as "AS1234 Name".
		info.ASN, info.Org = splitASN(data.Org)
		return info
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
			info.Country = info.Region
		}
	}
	return &info
}

// splitASN separates a leading "AS<number>" from the provider name.
//
// The ASN is only reported when the token really is numeric. Copying the whole
// org string into an ASN field would present a company name as a registered
// number, which is the kind of invented detail this build removes.
func splitASN(org string) (asn, rest string) {
	fields := strings.Fields(org)
	if len(fields) == 0 {
		return "", ""
	}
	token := fields[0]
	if strings.HasPrefix(strings.ToUpper(token), "AS") {
		if _, err := strconv.Atoi(token[2:]); err == nil {
			return strings.ToUpper(token), strings.Join(fields[1:], " ")
		}
	}
	return "", org
}
