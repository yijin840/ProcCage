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

const (
	// upstreamDialTimeout bounds the TCP connect to the SOCKS endpoint.
	upstreamDialTimeout = 5 * time.Second
	// socks5HandshakeTimeout bounds the whole SOCKS5 negotiation, so a dead
	// upstream cannot pin a handler goroutine indefinitely.
	socks5HandshakeTimeout = 10 * time.Second
)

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

	// mu guards paused and conns together, and that pairing is the point.
	//
	// An atomic pause flag plus a separately locked connection set leaves a
	// window: the accept loop reads paused=false, then Pause() sets the flag and
	// drains an empty set, then the handler registers its connection - which now
	// keeps forwarding through the upstream that was just retired. Holding one
	// lock across "check the gate and register" removes that window, so after
	// Pause returns there is no live connection and no new one can slip in.
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	paused bool

	// wg counts handler goroutines so Stop can wait for them before releasing
	// the shared block they read from.
	wg sync.WaitGroup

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
		conns:    map[net.Conn]struct{}{},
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

// Stop tears everything down.
//
// The order matters for correctness, not tidiness. Readiness is cleared first so
// a hook that is still running fails closed instead of connecting to a dying
// listener. Then the listener closes so no new connection is admitted, all live
// connections are closed so their handlers unblock, and only after every handler
// has returned is the shared block released - freeing it while a handler was
// still reading it would be a use-after-free.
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

		// Under the gate lock so no handler can register after the drain.
		r.mu.Lock()
		r.paused = true
		live := make([]net.Conn, 0, len(r.conns))
		for c := range r.conns {
			live = append(live, c)
		}
		r.conns = map[net.Conn]struct{}{}
		r.mu.Unlock()
		for _, c := range live {
			_ = c.Close()
		}

		// Wait for handlers to finish before the shared block goes away.
		r.wg.Wait()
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
		// The gate and the registration happen under one lock. A paused relay
		// still accepts (the hook has already rewritten the destination, so
		// refusing at the listener would leave the client waiting) and closes at
		// once, which is what the client sees as a dead connection.
		if !r.admit(c) {
			r.accepted.Add(1)
			_ = c.Close()
			continue
		}
		r.accepted.Add(1)
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.handle(c)
		}()
	}
}

// admit registers a connection for forwarding, or reports that the gate is shut.
//
// Check-and-register is one atomic step. Splitting it is what allowed a
// connection to register microseconds after Pause had already drained the set,
// and that connection would then keep using the old upstream.
func (r *Relay) admit(c net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused {
		return false
	}
	r.conns[c] = struct{}{}
	return true
}

// Pause stops forwarding and drops every live proxied connection.
//
// Both halves are needed. Closing the listener would make the hook's redirects
// fail at connect time, but connections already established would keep carrying
// bytes through the old upstream, and those are exactly the ones that must not
// survive a node change.
func (r *Relay) Pause() {
	r.mu.Lock()
	r.paused = true
	live := make([]net.Conn, 0, len(r.conns))
	for c := range r.conns {
		live = append(live, c)
	}
	r.conns = map[net.Conn]struct{}{}
	r.mu.Unlock()

	for _, c := range live {
		_ = c.Close()
	}
}

// Resume clears the paused flag so new connections are forwarded again.
func (r *Relay) Resume() {
	r.mu.Lock()
	r.paused = false
	r.mu.Unlock()
}

// Paused reports the current gate position.
func (r *Relay) Paused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

func (r *Relay) untrack(c net.Conn) {
	r.mu.Lock()
	delete(r.conns, c)
	r.mu.Unlock()
}

func (r *Relay) handle(client net.Conn) {
	// The connection was already registered by admit() under the gate lock;
	// only the removal is left here.
	defer client.Close()
	defer r.untrack(client)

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
	// Released as soon as the destination is recovered, not deferred for the
	// life of the connection. The table holds 512 rows and a single idle keep-
	// alive connection would otherwise pin its row for minutes, so a browsing
	// session with a few hundred sockets could exhaust it and start failing new
	// connects closed. The seq pin guarantees this only clears the row this
	// connection actually registered.
	r.shared.release(port, entry.seq)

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

	up, err := net.DialTimeout("tcp", r.opts.Upstream, upstreamDialTimeout)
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

	// The upstream side is registered too, so Pause and Stop can close a
	// connection whose client is still idle: closing only the client would leave
	// the upstream socket open until the next byte moved.
	if !r.trackUpstream(client, up) {
		return
	}
	defer r.untrackUpstream(up)

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, up); done <- struct{}{} }()
	<-done
}

// trackUpstream registers the upstream side against the client connection so a
// pause can tear both halves down at once. It reports false when the gate closed
// during the handshake, in which case the caller must stop: the upstream is
// already closed and further work would use a dead socket.
func (r *Relay) trackUpstream(client, up net.Conn) bool {
	r.mu.Lock()
	if _, ok := r.conns[client]; !ok {
		// A pause happened while the handshake was in flight: the client was
		// closed and removed, so this connection must not start forwarding.
		r.mu.Unlock()
		_ = up.Close()
		return false
	}
	r.conns[up] = struct{}{}
	r.mu.Unlock()
	return true
}

func (r *Relay) untrackUpstream(up net.Conn) {
	r.mu.Lock()
	delete(r.conns, up)
	r.mu.Unlock()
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
	// The handshake is bounded: without a deadline a silently dead upstream
	// leaves this goroutine blocked in ReadFull forever, and it also holds the
	// client socket, so the managed application waits until it gives up. The
	// deadline is cleared on success because the connection is then piped and
	// must be allowed to idle for as long as the application keeps it open.
	_ = c.SetDeadline(time.Now().Add(socks5HandshakeTimeout))
	defer func() { _ = c.SetDeadline(time.Time{}) }()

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
