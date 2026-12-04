package control

import (
	"net"
	"os"
	"strconv"
	"testing"
)

// Optional: set PROCCAGE_TEST_SOCKS_PORT to exercise the real proxy; never logs the address.
func TestLiveProxyEgress(t *testing.T) {
	value := os.Getenv("PROCCAGE_TEST_SOCKS_PORT")
	if value == "" {
		t.Skip("set PROCCAGE_TEST_SOCKS_PORT to test an existing SOCKS proxy")
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("invalid SOCKS port")
	}
	info, err := ProbeEgress(port)
	if err != nil {
		t.Fatalf("proxy probe failed: %v", err)
	}
	if net.ParseIP(info.IP) == nil {
		t.Fatal("invalid egress address")
	}
	if info.Source == "" {
		t.Fatal("missing source")
	}
	t.Logf("proxy probe succeeded; source=%s, region available=%t, network owner available=%t", info.Source, info.Region != "", info.Org != "")
}
