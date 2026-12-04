// ProcCage PoC helper: isolated HTTP client and controllable SOCKS5 relay.
package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "socks" {
		serve()
		return
	}
	transport := &http.Transport{Proxy: nil}
	if raw := os.Getenv("PROCCAGE_POC_SOURCE_PORT"); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			fmt.Fprintln(os.Stderr, "invalid test source port")
			os.Exit(2)
		}
		dialer := &net.Dialer{Timeout: 4 * time.Second, LocalAddr: &net.TCPAddr{Port: port}}
		transport.DialContext = dialer.DialContext
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get("https://1.1.1.1/cdn-cgi/trace")
	if err != nil {
		fmt.Fprintln(os.Stderr, "request failed:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	ip := ""
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "ip=") {
			ip = strings.TrimPrefix(line, "ip=")
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"ip": ip, "status": resp.Status})
}
func serve() {
	ln, err := net.Listen("tcp4", "127.0.0.1:17897")
	if err != nil {
		panic(err)
	}
	fmt.Println("SOCKS_READY")
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(c)
	}
}
func handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	h := make([]byte, 2)
	if _, e := io.ReadFull(c, h); e != nil || h[0] != 5 {
		return
	}
	methods := make([]byte, int(h[1]))
	if _, e := io.ReadFull(c, methods); e != nil {
		return
	}
	_, _ = c.Write([]byte{5, 0})
	q := make([]byte, 4)
	if _, e := io.ReadFull(c, q); e != nil || q[1] != 1 {
		return
	}
	var host string
	switch q[3] {
	case 1:
		b := make([]byte, 4)
		if _, e := io.ReadFull(c, b); e != nil {
			return
		}
		host = net.IP(b).String()
	case 4:
		b := make([]byte, 16)
		if _, e := io.ReadFull(c, b); e != nil {
			return
		}
		host = net.IP(b).String()
	case 3:
		b := make([]byte, 1)
		if _, e := io.ReadFull(c, b); e != nil {
			return
		}
		d := make([]byte, int(b[0]))
		if _, e := io.ReadFull(c, d); e != nil {
			return
		}
		host = string(d)
	default:
		return
	}
	p := make([]byte, 2)
	if _, e := io.ReadFull(c, p); e != nil {
		return
	}
	upstream, e := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(p))), 4*time.Second)
	if e != nil {
		_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	fmt.Println("PROXIED_CONNECTION")
	_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	_ = c.SetDeadline(time.Time{})
	go io.Copy(upstream, c)
	_, _ = io.Copy(c, upstream)
}
