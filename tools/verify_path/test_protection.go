//go:build ignore

package main

import (
	"context"
	"fmt"
	"golang.org/x/sys/windows"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"time"
	"unsafe"
)

func main() {
	if len(os.Args)==4 && os.Args[1]=="childdns" {
		cmd:=exec.Command(os.Args[0],"dnsquerya",os.Args[2],os.Args[3])
		if err:=cmd.Run();err!=nil{os.Exit(5)}
		return
	}
	if (len(os.Args) == 3 || len(os.Args) == 4) && (os.Args[1] == "dnsquerya" || os.Args[1] == "dnsqueryutf8") {
		name, err := windows.BytePtrFromString(os.Args[2])
		if err != nil {
			os.Exit(2)
		}
		var record uintptr
		dll := windows.NewLazySystemDLL("dnsapi.dll")
		procName := "DnsQuery_A"
		if os.Args[1] == "dnsqueryutf8" {
			procName = "DnsQuery_UTF8"
		}
		code, _, _ := dll.NewProc(procName).Call(uintptr(unsafe.Pointer(name)), 1, 0, 0, uintptr(unsafe.Pointer(&record)), 0)
		hadRecord := record != 0
		if record != 0 {
			dll.NewProc("DnsRecordListFree").Call(record, 1)
		}
		if len(os.Args) == 4 && code == 0 && hadRecord {
			if err := os.WriteFile(os.Args[3], []byte("record returned and freed"), 0600); err != nil {
				os.Exit(3)
			}
		}
		fmt.Printf("DnsQuery_A completed: %d\n", code)
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "dnsqueryw" {
		name, err := windows.UTF16PtrFromString(os.Args[2])
		if err != nil {
			os.Exit(2)
		}
		var record uintptr
		dll := windows.NewLazySystemDLL("dnsapi.dll")
		code, _, _ := dll.NewProc("DnsQuery_W").Call(uintptr(unsafe.Pointer(name)), 1, 0, 0, uintptr(unsafe.Pointer(&record)), 0)
		if record != 0 {
			dll.NewProc("DnsRecordListFree").Call(record, 1)
		}
		fmt.Printf("DnsQuery_W completed: %d\n", code)
		return
	}
	if len(os.Args) == 3 && (os.Args[1] == "dnsansi" || os.Args[1] == "dnsex" || os.Args[1] == "dnsexasync") {
		// Initialize Winsock through Go without contacting an external host.
		if c, e := net.DialTimeout("tcp", "127.0.0.1:1", 100*time.Millisecond); e == nil {
			c.Close()
		}
		dll := windows.NewLazySystemDLL("ws2_32.dll")
		var result uintptr
		if os.Args[1] == "dnsansi" {
			name, err := windows.BytePtrFromString(os.Args[2])
			if err != nil {
				os.Exit(2)
			}
			code, _, _ := dll.NewProc("getaddrinfo").Call(uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&result)))
			if result != 0 {
				dll.NewProc("freeaddrinfo").Call(result)
			}
			fmt.Printf("ANSI resolver completed: %d\n", code)
		} else {
			name, err := windows.UTF16PtrFromString(os.Args[2])
			if err != nil {
				os.Exit(2)
			}
			var overlapped windows.Overlapped
			var ovPtr uintptr
			if os.Args[1] == "dnsexasync" {
				event, e := windows.CreateEvent(nil, 1, 0, nil)
				if e != nil {
					os.Exit(2)
				}
				defer windows.CloseHandle(event)
				overlapped.HEvent = event
				ovPtr = uintptr(unsafe.Pointer(&overlapped))
			}
			code, _, _ := dll.NewProc("GetAddrInfoExW").Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, uintptr(unsafe.Pointer(&result)), 0, ovPtr, 0, 0)
			if code == 997 && ovPtr != 0 {
				if wait, e := windows.WaitForSingleObject(overlapped.HEvent, 7000); e == nil && wait == windows.WAIT_OBJECT_0 {
					code, _, _ = dll.NewProc("GetAddrInfoExOverlappedResult").Call(ovPtr)
				}
			}
			if result != 0 {
				dll.NewProc("FreeAddrInfoExW").Call(result)
			}
			fmt.Printf("extended resolver completed: %d\n", code)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "systemdns" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := net.DefaultResolver.LookupHost(ctx, os.Args[2])
		fmt.Printf("system DNS lookup completed; error present: %t\n", err != nil)
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "nativecheck" {
		value := os.Getenv("HTTP_PROXY") + "\n" + os.Getenv("HTTPS_PROXY") + "\n" + os.Getenv("ALL_PROXY") + "\n" + os.Getenv("NO_PROXY")
		if err := os.WriteFile(os.Args[2], []byte(value), 0600); err != nil {
			os.Exit(4)
		}
		time.Sleep(4 * time.Second)
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "proxy" {
		if !testProxy("http://" + os.Args[2]) {
			os.Exit(3)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "tcp4" {
		if !testDirect(os.Args[2]) {
			os.Exit(3)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "udp4" {
		conn, err := net.DialTimeout("udp4", os.Args[2], time.Second)
		if err != nil {
			fmt.Println("udp dial:", err)
			return
		}
		defer conn.Close()
		_, err = conn.Write([]byte("proccage-udp-test"))
		fmt.Println("udp write result:", err)
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "tcp6" {
		testDirect(os.Args[2])
		return
	}
	fmt.Println("=== ProcCage WFP 保护测试程序 ===")
	fmt.Printf("PID: %d\n", os.Getpid())
	fmt.Printf("Path: %s\n", os.Args[0])

	// 测试 1：直连外网（应该被 WFP 阻断）
	fmt.Println("\n[测试1] 直连 1.1.1.1:80（不依赖 DNS）")
	testDirect("1.1.1.1:80")

	// 测试 2：通过本地代理（应该被允许）
	fmt.Println("\n[测试2] 通过代理 127.0.0.1:17898")
	testProxy("http://127.0.0.1:17898")

	// 测试 3：直连其他本地服务（根据规则可能允许或阻断）
	fmt.Println("\n[测试3] 连接 127.0.0.1:19090 (独立 Mihomo 控制器)")
	testDirect("127.0.0.1:19090")

	fmt.Println("\n=== 测试完成 ===")
}

func testDirect(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		fmt.Printf("  ❌ 连接失败: %v\n", err)
		return false
	}
	defer conn.Close()
	fmt.Printf("  ✅ 连接成功: %s\n", conn.RemoteAddr())
	return true
}

func testProxy(proxyURL string) bool {
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: func(*http.Request) (*url.URL, error) {
				return url.Parse(proxyURL)
			},
		},
		Timeout: 10 * time.Second,
	}

	resp, err := client.Get("http://httpbin.org/ip")
	if err != nil {
		fmt.Printf("  ❌ 请求失败: %v\n", err)
		return false
	}
	defer resp.Body.Close()

	fmt.Printf("  ✅ 请求成功: HTTP %d\n", resp.StatusCode)
	return resp.StatusCode == http.StatusOK
}
