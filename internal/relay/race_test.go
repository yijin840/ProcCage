package relay

import (
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

// TestPauseLeavesNoLiveConnectionUnderRace hammers the window that used to exist
// between "read the pause flag" and "register the connection".
//
// The old code checked an atomic flag and then registered the connection under a
// separate lock, so a connection could register just after Pause had drained the
// set. It survived the pause and kept forwarding through the retired upstream.
// This test accepts connections continuously while pausing, then asserts that
// nothing is left registered. Run with -race, it also catches unsynchronised
// access to the table.
func TestPauseLeavesNoLiveConnectionUnderRace(t *testing.T) {
	r, err := Start(Options{Upstream: "127.0.0.1:1", FakeDNS: false})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = r.Stop() }()

	addr := "127.0.0.1:" + strconv.Itoa(r.Port())

	stop := make(chan struct{})
	var wg sync.WaitGroup

	// A steady stream of dials, so registrations race the pauses.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				c, derr := net.Dial("tcp", addr)
				if derr != nil {
					continue
				}
				// Keep it open briefly so it would be registered if it wins.
				time.Sleep(2 * time.Millisecond)
				_ = c.Close()
			}
		}()
	}

	// Pause repeatedly while connections are arriving.
	for i := 0; i < 40; i++ {
		time.Sleep(3 * time.Millisecond)
		r.Pause()
	}
	close(stop)
	wg.Wait()

	// Give handlers a moment to unwind after their sockets were closed.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		n := len(r.conns)
		r.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	r.mu.Lock()
	n := len(r.conns)
	r.mu.Unlock()
	t.Fatalf("a connection survived Pause: %d still registered", n)
}

// Stop must not leave handlers running against a freed shared block. If it
// returns while a handler is still reading, -race reports a data race on the
// shared state, so reaching the assertions at all is part of the evidence.
func TestStopDrainsHandlersBeforeReleasingShared(t *testing.T) {
	r, err := Start(Options{Upstream: "127.0.0.1:1", FakeDNS: false})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	addr := "127.0.0.1:" + strconv.Itoa(r.Port())
	var conns []net.Conn
	for i := 0; i < 8; i++ {
		if c, derr := net.Dial("tcp", addr); derr == nil {
			conns = append(conns, c)
		}
	}
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()

	done := make(chan struct{})
	go func() {
		_ = r.Stop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return within 5s; handlers were not drained")
	}

	// Every client connection must be dead after Stop.
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		buf := make([]byte, 1)
		if _, rerr := c.Read(buf); rerr == nil {
			t.Fatal("a connection was still readable after Stop")
		}
	}
}
