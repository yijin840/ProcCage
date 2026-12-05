package relay

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

// startPauseRelay brings up a real relay with a listener pointing at a closed
// upstream. It is used to test the gate, not the proxy path.
func startPauseRelay(t *testing.T) *Relay {
	t.Helper()
	r, err := Start(Options{
		Upstream: "127.0.0.1:1", // closed on purpose: no upstream needed here
		FakeDNS:  false,
	})
	if err != nil {
		t.Fatalf("start relay: %v", err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	return r
}

// A paused relay must close an incoming connection instead of forwarding it.
// The client sees EOF rather than silence, which is what "断了" means to the
// application on the other side.
func TestPausedRelayClosesNewConnections(t *testing.T) {
	r := startPauseRelay(t)
	r.Pause()

	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(r.Port()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 1)
	if _, err := c.Read(buf); err == nil {
		t.Fatal("paused relay kept the connection open")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("paused relay left the client hanging instead of closing")
	}
}

// Pause must drop connections that were already established. Keeping them
// alive would let traffic keep flowing through the upstream that was just
// replaced.
func TestPauseDropsEstablishedConnections(t *testing.T) {
	r := startPauseRelay(t)

	clientSide, serverSide := net.Pipe()
	defer clientSide.Close()

	// Register the server side the way the accept gate does, then pause.
	if !r.admit(serverSide) {
		t.Fatal("admit rejected before pause")
	}

	r.Pause()

	// A closed connection on the tracked side must be visible to the peer.
	_ = clientSide.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	if _, err := clientSide.Read(buf); err == nil {
		t.Fatal("tracked connection survived Pause")
	}

	r.mu.Lock()
	n := len(r.conns)
	r.mu.Unlock()
	if n != 0 {
		t.Fatalf("connection table not cleared: %d entries", n)
	}
}

// Resume reopens the gate without needing a restart, which is what the switch
// flow relies on: pause, verify the new channel, resume.
func TestResumeReopensGate(t *testing.T) {
	r := startPauseRelay(t)
	r.Pause()
	if !r.Paused() {
		t.Fatal("Pause did not take effect")
	}
	r.Resume()
	if r.Paused() {
		t.Fatal("Resume did not clear the gate")
	}

	// With the gate open the relay accepts and tries the upstream. The upstream
	// is closed, so the result is a failure count, not a hang.
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(r.Port()))
	if err != nil {
		t.Fatalf("dial after resume: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c.Write([]byte{0x05, 0x01, 0x00})
	_, _ = io.ReadAll(io.LimitReader(c, 1))

	if r.Stats().Accepted == 0 {
		t.Fatal("resumed relay did not accept the connection")
	}
}
