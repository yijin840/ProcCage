// Observe outbound TCP connections of a given PID using GetExtendedTcpTable.
// Read-only: no firewall changes, no packet injection, no administrator needed.
//
// Usage: observer.exe <pid> [pollCount]
package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type tcpRow struct {
	dwState      uint32
	dwLocalAddr  uint32
	dwLocalPort  uint32
	dwRemoteAddr uint32
	dwRemotePort uint32
	dwOwningPid  uint32
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: observer.exe <pid> [pollCount]")
		os.Exit(2)
	}
	pid, _ := strconv.Atoi(os.Args[1])
	polls := 3
	if len(os.Args) > 2 {
		polls, _ = strconv.Atoi(os.Args[2])
	}

	iphlpapi := windows.NewLazySystemDLL("iphlpapi.dll")
	getTable := iphlpapi.NewProc("GetExtendedTcpTable")

	for i := 0; i < polls; i++ {
		var size uint32
		getTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, 2 /*AF_INET*/, 5 /*TCP_TABLE_OWNER_PID_CONNECTIONS*/, 0)
		if size == 0 {
			fmt.Println("[observer] could not determine table size")
			break
		}
		buf := make([]byte, size+64)
		r, _, _ := getTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, 2, 5, 0)
		if r != 0 {
			fmt.Printf("[observer] GetExtendedTcpTable failed: %v\n", r)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		count := *(*uint32)(unsafe.Pointer(&buf[0]))
		if i == 0 {
			fmt.Printf("[observer] tcp table entries=%d size=%d rowSize=%d\n",
				count, size, unsafe.Sizeof(tcpRow{}))
		}
		rows := (*[1 << 20]tcpRow)(unsafe.Pointer(&buf[4]))[:count:count]
		if i == 0 {
			for k := 0; k < 3 && k < len(rows); k++ {
				fmt.Printf("[observer] sample row %d: state=%d pid=%d\n", k, rows[k].dwState, rows[k].dwOwningPid)
			}
		}
		for _, row := range rows {
			if int(row.dwOwningPid) != pid {
				continue
			}
			remote := net.IPv4(byte(row.dwRemoteAddr), byte(row.dwRemoteAddr>>8),
				byte(row.dwRemoteAddr>>16), byte(row.dwRemoteAddr>>24))
			// Ports are stored as 16-bit values in network byte order inside
			// the low word of the DWORD.
			rport := (row.dwRemotePort & 0xFF) << 8 | (row.dwRemotePort >> 8) & 0xFF
			public := !remote.IsLoopback() && !remote.IsPrivate() && !remote.IsUnspecified()
			fmt.Printf("[observer] pid=%d state=%d remote=%s:%d %s\n",
				pid, row.dwState, remote.String(), rport,
				map[bool]string{true: "PUBLIC", false: "local/private"}[public])
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Printf("[observer] done for pid=%d\n", pid)
}
