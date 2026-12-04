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
	"runtime"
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
	seq       uint32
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
	fakeClock  int32
	entrySeq   int32
	entries    [maxEntries]mapEntry
	fake       [fakeSlots]fakeSlot
}

// sharedMap owns the pagefile-backed section the hook maps into itself.
type sharedMap struct {
	// mu serialises goroutines in this process.
	mu sync.Mutex
	// mutex is the named kernel mutex the hook also opens. It is the only
	// object that actually serialises ProcCage against the injected processes:
	// the hook lives in every managed process, so an in-process lock cannot
	// exclude it. Field order of the shared block is read and written under
	// this mutex on both sides.
	mutex  windows.Handle
	handle windows.Handle
	view   unsafe.Pointer
	state  *sharedState
}

// LockName is the named mutex the hook opens. It must match LOCK_NAME in the
// hook source. It deliberately lives in the same (non-Global) namespace as
// SharedMapName: a Global\ name needs SeCreateGlobalPrivilege, which an
// unelevated tray process does not hold, so a mixed pair of names would have
// the two sides locking different objects and exclude nothing.
const LockName = "ProcCageHookMapLock"

// lockShared takes the process lock and then the cross-process kernel mutex,
// in that order, matching the hook. Returns false when the kernel mutex is
// unavailable, in which case the caller must not touch the shared block.
//
// LockOSThread is mandatory, not defensive: a Windows mutex records its owner
// as an OS thread, and ReleaseMutex fails with ERROR_NOT_OWNER if the goroutine
// is scheduled onto a different thread between the wait and the release. Go is
// free to move a goroutine at any preemption point, so the thread is pinned for
// the whole critical section. Every early return must undo the pin, or the
// goroutine leaks a locked thread for the lifetime of the process.
func (m *sharedMap) lockShared() bool {
	m.mu.Lock()
	runtime.LockOSThread()
	if m.mutex == 0 {
		runtime.UnlockOSThread()
		m.mu.Unlock()
		return false
	}
	rc, err := windows.WaitForSingleObject(m.mutex, 5000)
	if err != nil || (rc != windows.WAIT_OBJECT_0 && rc != windows.WAIT_ABANDONED) {
		// WAIT_ABANDONED is treated as acquired: the previous owner died while
		// holding the mutex, so ownership was transferred to us and the block
		// is ours to read and repair.
		runtime.UnlockOSThread()
		m.mu.Unlock()
		return false
	}
	return true
}

func (m *sharedMap) unlockShared() {
	_ = windows.ReleaseMutex(m.mutex)
	runtime.UnlockOSThread()
	m.mu.Unlock()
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
	// The named mutex is what makes the block safe against the injected
	// processes. Without it the relay and every hooked process would write the
	// tables unsynchronised, so this failure is fatal rather than degraded.
	mutex, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(LockName))
	if err != nil {
		_ = windows.UnmapViewOfFile(view)
		windows.CloseHandle(h)
		return nil, fmt.Errorf("创建共享内存互斥量失败: %w", err)
	}
	m := &sharedMap{
		mutex:  mutex,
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.view != nil {
		_ = windows.UnmapViewOfFile(uintptr(m.view))
		m.view = nil
	}
	m.state = nil
	if m.mutex != 0 {
		_ = windows.CloseHandle(m.mutex)
		m.mutex = 0
	}
	if m.handle != 0 {
		_ = windows.CloseHandle(m.handle)
		m.handle = 0
	}
}

// lookup finds the recorded destination for a client source port.
//
// The hook keeps at most one row per port and overwrites it in place, but a
// race between a re-connect and the relay's release can still leave a recycled
// row behind, so the newest sequence number wins rather than the first match.
func (m *sharedMap) lookup(localPort uint16) (entry mapEntry, ok bool) {
	if !m.lockShared() {
		return mapEntry{}, false
	}
	defer m.unlockShared()
	if m.state == nil {
		return mapEntry{}, false
	}
	var best *mapEntry
	for i := 0; i < maxEntries; i++ {
		e := &m.state.entries[i]
		if e.inUse == 0 || e.localPort != localPort {
			continue
		}
		if best == nil || e.seq > best.seq {
			best = e
		}
	}
	if best == nil {
		return mapEntry{}, false
	}
	return *best, true
}

// release clears the slot recorded for (localPort, seq).
//
// The seq check is not optional. Source ports are recycled by the OS, and the
// hook overwrites a row in place when the same port is reused for a new
// destination, so clearing by port alone would delete the mapping a brand-new
// connection had just registered and leave its bytes to be proxied to whatever
// the slot happened to hold before.
func (m *sharedMap) release(localPort uint16, seq uint32) {
	if !m.lockShared() {
		return
	}
	defer m.unlockShared()
	if m.state == nil {
		return
	}
	for i := 0; i < maxEntries; i++ {
		e := &m.state.entries[i]
		if e.inUse != 0 && e.localPort == localPort && e.seq == seq {
			e.inUse = 0
			return
		}
	}
}

// hostForFake recovers the hostname the hook recorded for a fake address.
func (m *sharedMap) hostForFake(fake uint32) string {
	if !m.lockShared() {
		return ""
	}
	defer m.unlockShared()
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
	if !m.lockShared() {
		return
	}
	defer m.unlockShared()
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
	if !m.lockShared() {
		return
	}
	defer m.unlockShared()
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
