package relay

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Options controls what the relay does with traffic it receives.
type Options struct {
	// Upstream is the SOCKS5 endpoint managed applications are routed to,
	// normally the dedicated Clash mixed port.
	Upstream string
	// BlockUDP drops non-loopback UDP at the hook, not here. The flag is
	// published to the hook so both sides agree on the mode.
	BlockUDP bool
	// BlockIPv6 refuses IPv6 connects at the hook.
	BlockIPv6 bool
	// FakeDNS answers DNS locally with synthesised Fake-IP addresses.
	FakeDNS bool
}

// Stats is a snapshot of relay counters, useful for diagnostics and tests.
type Stats struct {
	Accepted     int64
	Proxied      int64
	UpstreamFail int64
	NoMapping    int64
}

// Relay is a running local relay: a TCP listener for rewritten connections and
// an optional UDP listener that answers DNS.
type Relay struct {
	opts     Options
	shared   *sharedMap
	listener net.Listener
	dnsConn  *net.UDPConn
	port     int
	dnsPort  int

	accepted     atomic.Int64
	proxied      atomic.Int64
	upstreamFail atomic.Int64
	noMapping    atomic.Int64

	closeOnce sync.Once
	done      chan struct{}
}

// Start binds the listeners, creates the shared block, and publishes readiness.
// The hook cannot redirect anything until this returns successfully.
func Start(opts Options) (*Relay, error) {
	if opts.Upstream == "" {
		return nil, errors.New("上游地址为空")
	}

	sm, err := openSharedMap()
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		sm.close()
		return nil, fmt.Errorf("监听中继端口失败: %w", err)
	}

	r := &Relay{
		opts:     opts,
		shared:   sm,
		listener: ln,
		port:     ln.Addr().(*net.TCPAddr).Port,
		done:     make(chan struct{}),
	}

	if opts.FakeDNS {
		conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			ln.Close()
			sm.close()
			return nil, fmt.Errorf("启动 DNS 合成器失败: %w", err)
		}
		r.dnsConn = conn
		r.dnsPort = conn.LocalAddr().(*net.UDPAddr).Port
		go r.dnsLoop(conn)
	}

	sm.setSwitches(r.port, r.dnsPort, opts.BlockUDP, opts.BlockIPv6, opts.FakeDNS)
	go r.acceptLoop()
	return r, nil
}

// Port is the TCP port the hook rewrites connections to.
func (r *Relay) Port() int { return r.port }

// DNSPort is the UDP port the hook redirects DNS to, or 0 when disabled.
func (r *Relay) DNSPort() int { return r.dnsPort }

// Stats returns a consistent snapshot of the counters.
func (r *Relay) Stats() Stats {
	return Stats{
		Accepted:     r.accepted.Load(),
		Proxied:      r.proxied.Load(),
		UpstreamFail: r.upstreamFail.Load(),
		NoMapping:    r.noMapping.Load(),
	}
}

// Stop tears everything down. Readiness is cleared first so a hook that is
// still running fails closed instead of connecting to a dying listener.
func (r *Relay) Stop() error {
	var err error
	r.closeOnce.Do(func() {
		r.shared.setRelayNotReady()
		if r.listener != nil {
			err = r.listener.Close()
		}
		if r.dnsConn != nil {
			_ = r.dnsConn.Close()
		}
		close(r.done)
		r.shared.close()
	})
	return err
}

func (r *Relay) acceptLoop() {
	for {
		c, err := r.listener.Accept()
		if err != nil {
			select {
			case <-r.done:
				return
			default:
			}
			continue
		}
		r.accepted.Add(1)
		go r.handle(c)
	}
}

func (r *Relay) handle(client net.Conn) {
	defer client.Close()

	// The hook rewrote the destination but kept the client socket's own source
	// port, which is how the original destination is recovered.
	_, portStr, err := net.SplitHostPort(client.RemoteAddr().String())
	if err != nil {
		return
	}
	port, err := parsePort(portStr)
	if err != nil {
		return
	}

	entry, ok := r.shared.lookup(port)
	if !ok {
		r.noMapping.Add(1)
		return
	}
	defer r.shared.release(port)

	host := cString(entry.origHost[:])
	addr := net.IPv4(byte(entry.origAddr), byte(entry.origAddr>>8),
		byte(entry.origAddr>>16), byte(entry.origAddr>>24))

	// A Fake-IP destination carries no real address; recover the hostname so
	// the upstream resolves the name remotely and no local DNS is involved.
	if host == "" {
		if h := r.shared.hostForFake(entry.origAddr); h != "" {
			host = h
		}
	}

	up, err := net.DialTimeout("tcp", r.opts.Upstream, 5*time.Second)
	if err != nil {
		// No direct fallback: the destination was already rewritten, so the
		// client sees a closed connection rather than a leak.
		r.upstreamFail.Add(1)
		return
	}
	defer up.Close()

	if err := socks5Connect(up, host, addr, entry.origPort); err != nil {
		r.upstreamFail.Add(1)
		return
	}
	r.proxied.Add(1)

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, up); done <- struct{}{} }()
	<-done
}

func parsePort(s string) (uint16, error) {
	var n int
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("端口无效: %q", s)
		}
		n = n*10 + int(c-'0')
		if n > 65535 {
			return 0, fmt.Errorf("端口越界: %q", s)
		}
	}
	return uint16(n), nil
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
		return fmt.Errorf("SOCKS5 认证被拒绝: % x", resp)
	}

	req := []byte{0x05, 0x01, 0x00}
	if host != "" {
		if len(host) > 255 {
			return errors.New("主机名过长")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, []byte(host)...)
	} else {
		v4 := ip.To4()
		if v4 == nil {
			return errors.New("目标地址无效")
		}
		req = append(req, 0x01)
		req = append(req, v4...)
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
		return fmt.Errorf("SOCKS5 响应版本无效: %d", reply[0])
	}
	if reply[1] != 0x00 {
		return fmt.Errorf("SOCKS5 连接失败: 0x%02x", reply[1])
	}
	switch reply[3] {
	case 0x01:
		_, err := io.ReadFull(c, make([]byte, 6))
		return err
	case 0x03:
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return err
		}
		_, err := io.ReadFull(c, make([]byte, int(l[0])+2))
		return err
	case 0x04:
		_, err := io.ReadFull(c, make([]byte, 18))
		return err
	}
	return fmt.Errorf("SOCKS5 未知地址类型: 0x%02x", reply[3])
}

var _ = log.Printf
