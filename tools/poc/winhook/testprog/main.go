// Go test program for the inline-hook PoC.
//
// Built with the standard toolchain so it exercises the same net.Dial path as
// a real Go application: WSASocketW + ConnectEx over IOCP, and GetAddrInfoW
// for name resolution. That is exactly the path the hook must catch.
//
// Usage:
//   testprog.exe                 run one HTTP GET in this process
//   testprog.exe -child          also spawn a child copy that does its own GET
//   testprog.exe -url <url>      override target
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"
)

func main() {
	url := flag.String("url", "http://example.com/", "target URL")
	child := flag.Bool("child", false, "also spawn a child that performs its own request")
	delay := flag.Int("delay", 0, "seconds to stay alive after the request (for observation)")
	repeat := flag.Int("repeat", 1, "number of requests")
	interval := flag.Int("interval", 0, "milliseconds between requests")
	flag.Parse()

	fmt.Printf("[testprog] pid=%d ppid=%d\n", os.Getpid(), os.Getppid())

	// Child first so the parent's result is printed last.
	if *child {
		cmd := exec.Command(os.Args[0], "-url", *url)
		out, err := cmd.CombinedOutput()
		fmt.Printf("[testprog] child pid=%d output=%q err=%v\n", cmd.Process.Pid, trim(out), err)
	}

	var body string
	for i := 0; i < *repeat; i++ {
		var err error
		body, err = doGet(*url)
		if err != nil {
			fmt.Printf("[testprog] RESULT=ERROR request=%d err=%v\n", i, err)
			os.Exit(1)
		}
		fmt.Printf("[testprog] request=%d RESULT=OK body=%q\n", i, trim([]byte(body)))
		if *interval > 0 && i+1 < *repeat {
			time.Sleep(time.Duration(*interval) * time.Millisecond)
		}
	}
	if *delay > 0 {
		fmt.Printf("[testprog] staying alive %ds for observation\n", *delay)
		time.Sleep(time.Duration(*delay) * time.Second)
	}
}

func doGet(url string) (string, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("status=%d %s", resp.StatusCode, string(b)), nil
}

func trim(b []byte) string {
	s := string(b)
	if len(s) > 300 {
		s = s[:300] + "...(truncated)"
	}
	return s
}
