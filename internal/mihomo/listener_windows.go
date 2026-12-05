package mihomo

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// OwnsListener checks that the process managed by this object owns an exact
// IPv4 loopback listener. A successful check is a point-in-time fact, not a
// guarantee that the core stays alive or that the selected exit is healthy.
func (d *DedicatedCore) OwnsListener(port uint16) (bool, error) {
	running, pid := d.ProcessState()
	if !running {
		return false, nil
	}
	owners, err := loopbackListenerOwners(port)
	if err != nil {
		return false, err
	}
	for _, owner := range owners {
		if owner == uint32(pid) {
			return true, nil
		}
	}
	return false, nil
}

func loopbackListenerOwners(port uint16) ([]uint32, error) {
	var size uint32
	r, _, _ := getExtendedTCPTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, 3, 0)
	if syscall.Errno(r) != windows.ERROR_INSUFFICIENT_BUFFER {
		return nil, fmt.Errorf("TCP table sizing failed: %v", syscall.Errno(r))
	}
	for attempt := 0; attempt < 3; attempt++ {
		if size < 4 || size > 16<<20 {
			return nil, errors.New("invalid TCP table size")
		}
		buf := make([]byte, size)
		r, _, _ = getExtendedTCPTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, 3, 0)
		if syscall.Errno(r) == windows.ERROR_INSUFFICIENT_BUFFER {
			continue
		}
		if r != 0 {
			return nil, fmt.Errorf("TCP table query failed: %v", syscall.Errno(r))
		}
		if size > uint32(len(buf)) {
			return nil, errors.New("invalid TCP table result")
		}
		return parseLoopbackListeners(buf[:size], port)
	}
	return nil, errors.New("TCP table changed repeatedly")
}

func parseLoopbackListeners(buf []byte, port uint16) ([]uint32, error) {
	if len(buf) < 4 {
		return nil, errors.New("short TCP table")
	}
	count := binary.LittleEndian.Uint32(buf[:4])
	const rowSize = 24
	if uint64(count) > uint64((len(buf)-4)/rowSize) {
		return nil, errors.New("invalid TCP row count")
	}
	var owners []uint32
	for i := uint32(0); i < count; i++ {
		row := buf[4+int(i)*rowSize:]
		if binary.LittleEndian.Uint32(row[:4]) == 2 && row[4] == 127 && row[5] == 0 && row[6] == 0 && row[7] == 1 && binary.BigEndian.Uint16(row[8:10]) == port {
			owners = append(owners, binary.LittleEndian.Uint32(row[20:24]))
		}
	}
	return owners, nil
}
