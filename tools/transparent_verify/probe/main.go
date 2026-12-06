package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

var keepClient *http.Client

func oneLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	s = strings.ReplaceAll(s, "\r\n", "|")
	return strings.ReplaceAll(s, "\n", "|")
}

func httpGet(network, target string, keepAlive bool) string {
	var cl *http.Client
	if keepAlive {
		if keepClient == nil {
			dialer := &net.Dialer{Timeout: 8 * time.Second}
			keepClient = &http.Client{
				Timeout: 10 * time.Second,
				Transport: &http.Transport{
					DisableKeepAlives: false,
					MaxIdleConns:      4,
					DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
						return dialer.DialContext(ctx, network, addr)
					},
				},
			}
		}
		cl = keepClient
	} else {
		dialer := &net.Dialer{Timeout: 8 * time.Second}
		cl = &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
					return dialer.DialContext(ctx, network, addr)
				},
			},
		}
	}
	resp, err := cl.Get(target)
	if err != nil {
		return "ERR:" + err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Sprintf("OK(%d):%s", resp.StatusCode, oneLine(b))
}

func httpViaProxy(proxyRaw, target string) string {
	pu, err := url.Parse(proxyRaw)
	if err != nil {
		return "ERR_PARSE:" + err.Error()
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	tr := &http.Transport{
		DisableKeepAlives: true,
		Proxy:             http.ProxyURL(pu),
		DialContext:       dialer.DialContext,
	}
	cl := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	resp, err := cl.Get(target)
	if err != nil {
		return "ERR:" + err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Sprintf("OK(%d):%s", resp.StatusCode, oneLine(b))
}

func udpDnsQuery(server, domain string) string {
	conn, err := net.DialTimeout("udp4", server, 5*time.Second)
	if err != nil {
		return "ERR_DIAL:" + err.Error()
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	var q []byte
	q = append(q, 0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00)
	for _, label := range strings.Split(domain, ".") {
		q = append(q, byte(len(label)))
		q = append(q, label...)
	}
	q = append(q, 0x00, 0x00, 0x01, 0x00, 0x01)
	if _, err := conn.Write(q); err != nil {
		return "ERR_WRITE:" + err.Error()
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		return "ERR_READ:" + err.Error()
	}
	if n < 12 {
		return fmt.Sprintf("SHORT(%d)", n)
	}
	ancount := binary.BigEndian.Uint16(buf[6:8])
	var tail string
	if ancount > 0 && n >= 16 {
		tail = net.IP(buf[n-4 : n]).String()
	}
	return fmt.Sprintf("OK_UDP(ans=%d,ip=%s)", ancount, tail)
}

func main() {
	fmt.Printf("READY pid=%d exe=%s\n", os.Getpid(), os.Args[0])
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		parts := strings.Fields(strings.TrimSpace(sc.Text()))
		if len(parts) == 0 {
			continue
		}
		switch parts[0] {
		case "quit":
			return
		case "http4":
			fmt.Println(httpGet("tcp4", parts[1], false))
		case "http6":
			fmt.Println(httpGet("tcp6", parts[1], false))
		case "keep4":
			fmt.Println(httpGet("tcp4", parts[1], true))
		case "sysproxy":
			fmt.Println(httpViaProxy(parts[1], parts[2]))
		case "udpdns":
			fmt.Println(udpDnsQuery(parts[1], parts[2]))
		default:
			fmt.Println("UNKNOWN")
		}
	}
}
