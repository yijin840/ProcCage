package control

import (
	"encoding/json"
	"net"
	"testing"
)

func TestParseProbeIPinfo(t *testing.T) {
	info := parseProbe("https://ipinfo.io/json", `{"ip":"203.0.113.10","country":"JP","city":"Tokyo","org":"AS123 Example","timezone":"Asia/Tokyo"}`)
	if info == nil || info.IP != "203.0.113.10" || info.Region != "JP" || info.City != "Tokyo" || info.Source != "IPinfo" {
		b, _ := json.Marshal(info)
		t.Fatalf("unexpected info: %s", b)
	}
	// The ASN is reported separately from the operator name, and only when the
	// leading token really is a number.
	if info.ASN != "AS123" {
		t.Fatalf("ASN not split out: %q", info.ASN)
	}
	if info.Org != "Example" {
		t.Fatalf("operator name not stripped of the ASN: %q", info.Org)
	}
	if parseProbe("https://ipinfo.io/json", `{broken`) != nil {
		t.Fatal("invalid JSON accepted")
	}
}

// An org string that only looks like an ASN ("ASIA something") must not become
// an ASN field: the token has to be numeric.
func TestParseProbeDoesNotInventASN(t *testing.T) {
	info := parseProbe("https://ipinfo.io/json", `{"ip":"203.0.113.10","country":"JP","org":"ASIATELECOM Japan"}`)
	if info == nil {
		t.Fatal("expected info")
	}
	if info.ASN != "" {
		t.Fatalf("non-numeric token became an ASN: %q", info.ASN)
	}
	if info.Org != "ASIATELECOM Japan" {
		t.Fatalf("org must be left intact, got %q", info.Org)
	}
}
func TestParseProbeFallback(t *testing.T) {
	info := parseProbe("https://1.1.1.1/cdn-cgi/trace", "ip=203.0.113.9\nloc=US\n")
	if info == nil || info.IP != "203.0.113.9" || info.Region != "US" || info.Source != "Cloudflare" {
		t.Fatalf("bad fallback: %+v", info)
	}
}
func TestProbeEgressRequiresSOCKS(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if _, err := ProbeEgress(port); err == nil {
		t.Fatal("probe unexpectedly worked with closed SOCKS port")
	}
}
