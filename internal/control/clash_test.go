package control

import (
	"io"
	"net"
	"testing"
	"time"
)

func fakeSOCKS(t *testing.T, reply []byte, fragmented bool) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 3)
		if _, err = io.ReadFull(c, buf); err != nil {
			return
		}
		if fragmented {
			_, _ = c.Write(reply[:1])
			time.Sleep(20 * time.Millisecond)
			_, _ = c.Write(reply[1:])
		} else {
			_, _ = c.Write(reply)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}
func TestClashAliveSOCKSHandshake(t *testing.T) {
	t.Run("fragmented response", func(t *testing.T) {
		port := fakeSOCKS(t, []byte{5, 0}, true)
		ok, err := ClashAlive(port)
		if !ok || err != nil {
			t.Fatalf("valid SOCKS handshake rejected: %v", err)
		}
	})
	t.Run("unsupported authentication", func(t *testing.T) {
		port := fakeSOCKS(t, []byte{5, 2}, false)
		ok, err := ClashAlive(port)
		if ok || err == nil {
			t.Fatal("accepted unsupported authentication")
		}
	})
	t.Run("not socks", func(t *testing.T) {
		port := fakeSOCKS(t, []byte{4, 0}, false)
		ok, err := ClashAlive(port)
		if ok || err == nil {
			t.Fatal("accepted non-SOCKS response")
		}
	})
}
