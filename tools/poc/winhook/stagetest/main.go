// Stage A test program: UDP blocking, IPv6 blocking, and pure-Go DNS.
//
// Run it injected and uninjected to compare. Each check prints PASS/FAIL with
// the concrete error so the result is verifiable from the log alone.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	mode := flag.String("mode", "all", "all|udp|ipv6|dns")
	flag.Parse()

	switch *mode {
	case "udp":
		checkUDP()
	case "ipv6":
		checkIPv6()
	case "dns":
		checkDNS()
	case "dnsquery":
		checkDnsQuery()
	default:
		checkUDP()
		checkIPv6()
		checkDNS()
		checkDnsQuery()
	}
}

// checkDnsQuery calls dnsapi!DnsQuery_W directly, which is the other resolver
// entry point besides GetAddrInfoW.
func checkDnsQuery() {
	dnsapi := syscall.NewLazyDLL("dnsapi.dll")
	dnsQueryW := dnsapi.NewProc("DnsQuery_W")

	name, _ := syscall.UTF16PtrFromString("example.com")
	var record uintptr
	// DNS_TYPE_A = 1
	r, _, _ := dnsQueryW.Call(
		uintptr(unsafe.Pointer(name)),
		1,
		0, 0,
		uintptr(unsafe.Pointer(&record)),
		0,
	)
	if r != 0 {
		fmt.Printf("[dnsquery] DnsQuery_W returned %d\n", r)
		fmt.Println("[dnsquery] RESULT=ERROR")
		return
	}
	if record == 0 {
		fmt.Println("[dnsquery] RESULT=NO-RECORD")
		return
	}
	// DNS_RECORDW layout on x64: Data union starts at offset 32, and the A
	// variant puts IP4_ADDRESS there.
	ip := *(*uint32)(unsafe.Add(unsafe.Pointer(record), 32))
	b := []byte{byte(ip), byte(ip >> 8), byte(ip >> 16), byte(ip >> 24)}
	if b[0] == 198 && (b[1] == 18 || b[1] == 19) {
		fmt.Printf("[dnsquery] A -> %d.%d.%d.%d\n", b[0], b[1], b[2], b[3])
		fmt.Println("[dnsquery] RESULT=FAKE-IP")
		return
	}
	fmt.Printf("[dnsquery] A -> %d.%d.%d.%d\n", b[0], b[1], b[2], b[3])
	fmt.Println("[dnsquery] RESULT=REAL-IP")
}

// UDP to a public host on a non-DNS port must be refused when UDP blocking is
// on. Port 53 is deliberately avoided: that path is redirected to the local
// synthesizer by design, so it would not exercise the block.
func checkUDP() {
	conn, err := net.DialTimeout("udp", "8.8.8.8:9999", 3*time.Second)
	if err != nil {
		fmt.Printf("[udp] dial refused: %v\n", err)
		fmt.Println("[udp] RESULT=BLOCKED")
		return
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("proccage-udp-probe")); err != nil {
		fmt.Printf("[udp] write refused: %v\n", err)
		fmt.Println("[udp] RESULT=BLOCKED")
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		// No answer within the deadline is also a block for a datagram sent
		// to a host that will not reply, so treat a timeout as blocked only
		// when the write itself succeeded but nothing came back is ambiguous.
		// Report it explicitly so the log is honest.
		fmt.Printf("[udp] no reply (write succeeded, read failed): %v\n", err)
		fmt.Println("[udp] RESULT=NO-REPLY")
		return
	}
	fmt.Printf("[udp] got %d bytes from public host\n", n)
	fmt.Println("[udp] RESULT=LEAKED")
}

// IPv6 to a public address must be refused when IPv6 blocking is on.
func checkIPv6() {
	conn, err := net.DialTimeout("tcp6", "[2606:4700:4700::1111]:80", 3*time.Second)
	if err != nil {
		fmt.Printf("[ipv6] dial refused: %v\n", err)
		fmt.Println("[ipv6] RESULT=BLOCKED")
		return
	}
	conn.Close()
	fmt.Println("[ipv6] RESULT=LEAKED")
}

// A pure-Go resolver builds DNS packets itself. With Fake-IP it must still
// resolve, and the connection must be redirected to the relay.
func checkDNS() {
	// Force the pure-Go resolver for this process.
	os.Setenv("GODEBUG", "netdns=go")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	ips, err := net.DefaultResolver.LookupHost(ctx, "example.com")
	if err != nil {
		fmt.Printf("[dns] lookup failed: %v\n", err)
		fmt.Println("[dns] RESULT=FAIL")
		return
	}
	fmt.Printf("[dns] resolved example.com -> %v\n", ips)
	for _, ip := range ips {
		if ip4 := net.ParseIP(ip).To4(); ip4 != nil {
			// 198.18.0.0/15 means the synthesizer answered.
			if ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19) {
				fmt.Println("[dns] RESULT=FAKE-IP")
				return
			}
		}
	}
	fmt.Println("[dns] RESULT=REAL-IP")
}

var _ = http.MethodGet
