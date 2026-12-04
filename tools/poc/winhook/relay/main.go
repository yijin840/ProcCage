// Local relay for the inline-hook PoC.
//
// The hook rewrites every non-loopback ConnectEx/connect destination to
// 127.0.0.1:<relay port> and records (client source port -> original
// destination) in a shared memory block. This relay accepts those connections,
// looks the original destination up by source port, performs the SOCKS5
// handshake with the upstream, and pipes bytes both ways.
//
// If the upstream is unreachable the relay closes the connection and the test
// program gets an error - it never falls back to a direct connection, because
// the destination was already rewritten in the hook.
//
// Build: go build -o bin/relay.exe ./tools/poc/winhook/relay
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	mapName    = "ProcCageHookMap"
	maxEntries = 512
)

type mapEntry struct {
	localPort uint16
	origPort  uint16
	origAddr  uint32
	origHost  [256]byte
	inUse     int32
}

type hostRecord struct {
	fake  uint32
	host  [256]byte
	seq   uint32
	inUse int32
}

const fakeSlots = 4096

// The layout must match SharedState in hook/proccage_hook.c exactly.
type sharedState struct {
	relayPort  uint16
	_          [2]byte // padding so relayReady is 4-byte aligned
	relayReady int32
	entryCount int32
	dnsPort    int32
	blockUDP   int32
	blockIPv6  int32
	fakeDNS    int32
	fakeSeq    int32
	ringPos    int32
	entries    [maxEntries]mapEntry
	fake       [fakeSlots]hostRecord
}

var (
	state     *sharedState
	stateMu   sync.Mutex
	upstream  string
	statsMu   sync.Mutex
	accepted  int
	proxied   int
	upFail    int
)

func main() {
	listen := flag.String("listen", "127.0.0.1:17799", "relay listen address")
	up := flag.String("upstream", "127.0.0.1:17788", "upstream SOCKS5 address")
	blockUDP := flag.Bool("block-udp", true, "drop non-loopback UDP")
	blockIPv6 := flag.Bool("block-ipv6", true, "refuse IPv6 connects")
	fakeDNS := flag.Bool("fake-dns", true, "answer DNS with Fake-IP")
	flag.Parse()
	upstream = *up

	if err := openShared(); err != nil {
		log.Fatalf("shared mapping: %v", err)
	}

	dnsPort := 0
	if *fakeDNS {
		p, err := startDNS()
		if err != nil {
			log.Fatalf("dns synthesizer: %v", err)
		}
		dnsPort = p
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	stateMu.Lock()
	state.relayPort = uint16(port)
	state.dnsPort = int32(dnsPort)
	state.blockUDP = boolToInt32(*blockUDP)
	state.blockIPv6 = boolToInt32(*blockIPv6)
	state.fakeDNS = boolToInt32(*fakeDNS)
	atomicStore(&state.relayReady, 1)
	stateMu.Unlock()

	log.Printf("[relay] listening on %s, upstream %s", ln.Addr(), upstream)
	log.Printf("[relay] switches: blockUDP=%v blockIPv6=%v fakeDNS=%v dnsPort=%d",
		*blockUDP, *blockIPv6, *fakeDNS, dnsPort)
	log.Printf("[relay] ready flag published (port=%d)", port)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		log.Printf("[relay] shutting down: accepted=%d proxied=%d upstreamFail=%d",
			accepted, proxied, upFail)
		os.Exit(0)
	}()

	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("[relay] accept: %v", err)
			continue
		}
		statsMu.Lock()
		accepted++
		statsMu.Unlock()
		go handle(c)
	}
}

func boolToInt32(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func atomicStore(p *int32, v int32) {
	// A 4-byte aligned store is atomic on x64; no unsafe indirection needed.
	*p = v
}

func openShared() error {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	createFileMapping := k32.NewProc("CreateFileMappingW")
	mapViewOfFile := k32.NewProc("MapViewOfFile")

	name, _ := syscall.UTF16PtrFromString(mapName)
	size := uintptr(unsafe.Sizeof(sharedState{}))

	h, _, err := createFileMapping.Call(
		uintptr(syscall.InvalidHandle), 0,
		0x0004, /* PAGE_READWRITE */
		0, size, uintptr(unsafe.Pointer(name)),
	)
	if h == 0 {
		return fmt.Errorf("CreateFileMapping: %v", err)
	}
	view, _, err := mapViewOfFile.Call(h, 0x0002 /* FILE_MAP_WRITE */, 0, 0, size)
	if view == 0 {
		return fmt.Errorf("MapViewOfFile: %v", err)
	}
	state = (*sharedState)(unsafe.Pointer(view))
	return nil
}

func lookup(localPort uint16) *mapEntry {
	if state == nil {
		return nil
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	for i := 0; i < maxEntries; i++ {
		e := &state.entries[i]
		if e.inUse != 0 && e.localPort == localPort {
			return e
		}
	}
	return nil
}

func release(e *mapEntry) {
	if e == nil {
		return
	}
	stateMu.Lock()
	e.inUse = 0
	stateMu.Unlock()
}

func handle(client net.Conn) {
	defer client.Close()

	// The hook rewrote the destination but kept the client socket's own source
	// port, which is how the original destination is recovered.
	_, portStr, err := net.SplitHostPort(client.RemoteAddr().String())
	if err != nil {
		log.Printf("[relay] bad remote addr %v", err)
		return
	}
	port, _ := strconv.Atoi(portStr)
	e := lookup(uint16(port))
	if e == nil {
		log.Printf("[relay] no mapping for source port %d, dropping", port)
		return
	}
	defer release(e)

	host := cString(e.origHost[:])
	addr := net.IPv4(byte(e.origAddr), byte(e.origAddr>>8), byte(e.origAddr>>16), byte(e.origAddr>>24))
	// The client resolved the name to a Fake-IP via the hook. Recover the
	// original hostname so the upstream SOCKS5 CONNECT carries a domain
	// (ATYP=0x03) and remote DNS is used - no local DNS leak.
	if host == "" && state != nil {
		stateMu.Lock()
		for i := range state.fake {
			r := &state.fake[i]
			if r.inUse != 0 && r.fake == e.origAddr {
				host = cString(r.host[:])
				break
			}
		}
		stateMu.Unlock()
		if host != "" {
			log.Printf("[relay] recovered original hostname %s from Fake-IP", host)
		}
	}
	dest := fmt.Sprintf("%s:%d", addr.String(), e.origPort)
	if host != "" {
		dest = fmt.Sprintf("%s:%d", host, e.origPort)
	}
	log.Printf("[relay] srcPort=%d -> original dest %s", port, dest)

	up, err := net.DialTimeout("tcp", upstream, 5*time.Second)
	if err != nil {
		statsMu.Lock()
		upFail++
		statsMu.Unlock()
		log.Printf("[relay] upstream %s unreachable (%v); closing - no direct fallback", upstream, err)
		return
	}
	defer up.Close()

	if err := socks5Connect(up, host, addr, e.origPort); err != nil {
		statsMu.Lock()
		upFail++
		statsMu.Unlock()
		log.Printf("[relay] socks5 handshake failed: %v", err)
		return
	}
	statsMu.Lock()
	proxied++
	statsMu.Unlock()
	log.Printf("[relay] proxied srcPort=%d -> %s via %s", port, dest, upstream)

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, up); done <- struct{}{} }()
	<-done
}

func socks5Connect(c net.Conn, host string, ip net.IP, port uint16) error {
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		return err
	}
	if resp[0] != 0x05 || resp[1] != 0x00 {
		return fmt.Errorf("socks5 auth rejected: % x", resp)
	}

	req := []byte{0x05, 0x01, 0x00}
	if host != "" {
		req = append(req, 0x03, byte(len(host)))
		req = append(req, []byte(host)...)
	} else {
		req = append(req, 0x01)
		req = append(req, ip.To4()...)
	}
	pb := make([]byte, 2)
	binary.BigEndian.PutUint16(pb, port)
	req = append(req, pb...)

	if _, err := c.Write(req); err != nil {
		return err
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(c, reply); err != nil {
		return err
	}
	if reply[0] != 0x05 {
		return fmt.Errorf("socks5 reply ver %d", reply[0])
	}
	if reply[1] != 0x00 {
		return fmt.Errorf("socks5 connect failed code 0x%02x", reply[1])
	}
	// Drain the bound address.
	switch reply[3] {
	case 0x01:
		_, err := io.ReadFull(c, make([]byte, 4+2))
		return err
	case 0x03:
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return err
		}
		_, err := io.ReadFull(c, make([]byte, int(l[0])+2))
		return err
	case 0x04:
		_, err := io.ReadFull(c, make([]byte, 16+2))
		return err
	}
	return fmt.Errorf("socks5 unknown atyp 0x%02x", reply[3])
}

func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
