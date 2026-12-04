// Controlled SOCKS5 upstream for PoC observation.
//
// Purpose: the user's current Clash node has the same egress IP as a direct
// connection, so an egress-IP probe cannot tell proxied traffic from direct
// traffic. This server instead answers every CONNECT with a fixed marker, and
// logs every connection it receives. If the test program sees the marker, the
// traffic definitely went through the relay; if it sees a real HTTP response,
// the traffic escaped.
//
// Build: go build -o upstream.exe ./tools/poc/winhook/upstream
package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"sync/atomic"
)

// marker is returned instead of a real HTTP response. Any test program that
// prints this string was definitely served by this upstream.
const marker = "PROCCAGE-UPSTREAM-MARKER"

var connCount int64

func main() {
	addr := "127.0.0.1:17788"
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
	log.Printf("[upstream] listening on %s", addr)
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("[upstream] accept: %v", err)
			continue
		}
		n := atomic.AddInt64(&connCount, 1)
		go handle(c, n)
	}
}

func handle(c net.Conn, n int64) {
	defer c.Close()
	peer := c.RemoteAddr().String()
	log.Printf("[upstream] conn #%d from %s", n, peer)

	// SOCKS5 greeting: VER NMETHODS METHODS...
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil {
		log.Printf("[upstream] conn #%d greeting read: %v", n, err)
		return
	}
	if hdr[0] != 0x05 {
		log.Printf("[upstream] conn #%d not socks5 (ver=0x%02x)", n, hdr[0])
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		log.Printf("[upstream] conn #%d methods read: %v", n, err)
		return
	}
	// Reply: no authentication required.
	if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
		log.Printf("[upstream] conn #%d auth reply: %v", n, err)
		return
	}

	// Request: VER CMD RSV ATYP DST.ADDR DST.PORT
	req := make([]byte, 4)
	if _, err := io.ReadFull(c, req); err != nil {
		log.Printf("[upstream] conn #%d request read: %v", n, err)
		return
	}
	if req[0] != 0x05 || req[1] != 0x01 {
		log.Printf("[upstream] conn #%d unsupported cmd ver=0x%02x cmd=0x%02x", n, req[0], req[1])
		return
	}

	var host string
	switch req[3] {
	case 0x01: // IPv4
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 0x03: // domain name
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return
		}
		b := make([]byte, l[0])
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = string(b)
	case 0x04: // IPv6
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	default:
		log.Printf("[upstream] conn #%d unknown atyp 0x%02x", n, req[3])
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(c, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)
	log.Printf("[upstream] conn #%d CONNECT %s:%d (atyp=0x%02x)", n, host, port, req[3])

	// Success reply with a dummy bound address.
	if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		log.Printf("[upstream] conn #%d connect reply: %v", n, err)
		return
	}

	// Drain the client's first bytes (usually an HTTP request line) so the
	// client does not block on a full send buffer, then answer with the marker.
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := c.Read(buf); err != nil {
				return
			}
		}
	}()

	body := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(marker), marker)
	if _, err := c.Write([]byte(body)); err != nil {
		log.Printf("[upstream] conn #%d marker write: %v", n, err)
		return
	}
	log.Printf("[upstream] conn #%d served marker for %s:%d", n, host, port)
}
