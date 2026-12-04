package control

import (
	"fmt"
	"io"
	"net"
	"time"
)

// ClashAlive 探活 Clash 的 SOCKS5 端口：
// 先 TCP 握手，再发 SOCKS5 问候字节 05 01 00，期望回 05 00
func ClashAlive(port int) (bool, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false, err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return false, err
	}
	buf := make([]byte, 2)
	n, err := io.ReadFull(conn, buf)
	if err != nil {
		return false, err
	}
	if n < 2 || buf[0] != 0x05 {
		return false, fmt.Errorf("not a socks5 server: % x", buf[:n])
	}
	// Only unauthenticated SOCKS5 is supported by the configured proxy.
	if buf[1] != 0x00 {
		return false, fmt.Errorf("socks5 auth method unsupported: 0x%02x", buf[1])
	}
	return true, nil
}
