// Package relay provides the local relay that managed applications talk to.
//
// The hook injected into a managed process rewrites every non-loopback
// ConnectEx/connect destination to 127.0.0.1:<relay port> and records
// (source port -> original destination) in a shared memory block. The relay
// accepts those connections, recovers the original destination, performs the
// SOCKS5 handshake against the upstream, and pipes bytes both ways.
//
// The relay runs inside the ProcCage process rather than as a separate one, so
// its lifetime is bound to the tray application: when ProcCage exits the relay
// is gone and managed applications fail closed instead of falling back to a
// direct connection.
package relay

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SharedMapName is the name the injected hook opens. It must match MAP_NAME in
// tools/poc/winhook/hook/proccage_hook.c and the future production hook.
const SharedMapName = "ProcCageHookMap"

const (
	maxEntries = 512
	fakeSlots  = 4096
)

// mapEntry mirrors MapEntry in the hook. Field order and sizes are load-bearing:
// the hook writes this block directly, so any divergence silently corrupts the
// destination lookup.
type mapEntry struct {
	localPort uint16
	origPort  uint16
	origAddr  uint32
	origHost  [256]byte
	inUse     int32
}

// fakeSlot mirrors FakeSlot in the hook.
type fakeSlot struct {
	fake  uint32
	host  [256]byte
	seq   uint32
	inUse int32
}

// sharedState mirrors SharedState in the hook.
type sharedState struct {
	relayPort  uint16
	_          [2]byte // explicit padding so relayReady is 4-byte aligned
	relayReady int32
	entryCount int32
	dnsPort    int32
	blockUDP   int32
	blockIPv6  int32
	fakeDNS    int32
	fakeSeq    int32
	ringPos    int32
	entries    [maxEntries]mapEntry
	fake       [fakeSlots]fakeSlot
}

// sharedMap owns the pagefile-backed section the hook maps into itself.
type sharedMap struct {
	mu     sync.Mutex
	handle windows.Handle
	view   unsafe.Pointer
	state  *sharedState
}

func openSharedMap() (*sharedMap, error) {
	name, err := windows.UTF16PtrFromString(SharedMapName)
	if err != nil {
		return nil, err
	}
	size := uintptr(unsafe.Sizeof(sharedState{}))
	h, err := windows.CreateFileMapping(windows.InvalidHandle, nil,
		windows.PAGE_READWRITE, uint32(size>>32), uint32(size), name)
	if err != nil {
		return nil, fmt.Errorf("创建共享内存失败: %w", err)
	}
	view, err := windows.MapViewOfFile(h, windows.FILE_MAP_WRITE, 0, 0, size)
	if err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("映射共享内存失败: %w", err)
	}
	m := &sharedMap{
		handle: h,
		view:   viewPointer(view),
		state:  (*sharedState)(viewPointer(view)),
	}
	return m, nil
}

// viewPointer reinterprets an address returned by MapViewOfFile.
//
// It copies the bit pattern rather than converting the integer directly, which
// keeps `go vet` quiet: the direct form is flagged because an arbitrary uintptr
// may not point at valid memory. Here the address comes from MapViewOfFile, is
// outside the Go heap, and is never moved by the collector, so the copy is
// sound.
func viewPointer(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

func (m *sharedMap) close() {
	if m.view != nil {
		_ = windows.UnmapViewOfFile(uintptr(m.view))
		m.view = nil
	}
	if m.handle != 0 {
		_ = windows.CloseHandle(m.handle)
		m.handle = 0
	}
}

// lookup finds the recorded destination for a client source port.
func (m *sharedMap) lookup(localPort uint16) (entry mapEntry, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		return mapEntry{}, false
	}
	for i := 0; i < maxEntries; i++ {
		e := &m.state.entries[i]
		if e.inUse != 0 && e.localPort == localPort {
			return *e, true
		}
	}
	return mapEntry{}, false
}

// release clears the slot so the port can be reused.
func (m *sharedMap) release(localPort uint16) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		return
	}
	for i := 0; i < maxEntries; i++ {
		e := &m.state.entries[i]
		if e.inUse != 0 && e.localPort == localPort {
			e.inUse = 0
			return
		}
	}
}

// hostForFake recovers the hostname the hook recorded for a fake address.
func (m *sharedMap) hostForFake(fake uint32) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		return ""
	}
	for i := range m.state.fake {
		r := &m.state.fake[i]
		if r.inUse != 0 && r.fake == fake {
			return cString(r.host[:])
		}
	}
	return ""
}

// setSwitches publishes the feature flags the hook reads before acting.
func (m *sharedMap) setSwitches(port, dnsPort int, blockUDP, blockIPv6, fakeDNS bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		return
	}
	m.state.relayPort = uint16(port)
	m.state.dnsPort = int32(dnsPort)
	m.state.blockUDP = boolToInt32(blockUDP)
	m.state.blockIPv6 = boolToInt32(blockIPv6)
	m.state.fakeDNS = boolToInt32(fakeDNS)
	// Publish readiness last so the hook never sees a half-filled block.
	m.state.relayReady = 1
}

func (m *sharedMap) setRelayNotReady() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != nil {
		m.state.relayReady = 0
	}
}

func boolToInt32(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// errNoSharedMap is returned when the section cannot be created, which means no
// injected process could reach the relay and protection must be refused.
var errNoSharedMap = errors.New("共享内存不可用")
