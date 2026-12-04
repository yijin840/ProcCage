package relay

import (
	"encoding/binary"
	"net"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The hook writes this block from C. Any change to field order, size or
// alignment silently corrupts the destination lookup, so every number below was
// measured from the compiled production struct rather than derived from the Go
// mirror. The probe includes the hook source itself, so it cannot disagree with
// what ships:
//
//	gcc -I native/hook -I native/minhook/include -I native/minhook/src \
//	    -I native/minhook/src/hde -o layout.exe layout.c \
//	    native/minhook/src/{buffer,hook,trampoline}.c native/minhook/src/hde/hde64.c \
//	    -lws2_32 -ldnsapi
//
// Re-measure and update this test whenever a field is added, removed or
// reordered on either side.
func TestSharedLayoutMatchesHook(t *testing.T) {
	if got := unsafe.Sizeof(mapEntry{}); got != 272 {
		t.Fatalf("mapEntry size = %d, want 272", got)
	}
	if got := unsafe.Sizeof(fakeSlot{}); got != 268 {
		t.Fatalf("fakeSlot size = %d, want 268", got)
	}
	if got := unsafe.Sizeof(sharedState{}); got != 1237032 {
		t.Fatalf("sharedState size = %d, want 1237032", got)
	}

	// Header fields. dnsPort and everything after it must stay put: the hook
	// reads these before it acts, and a shift silently flips a feature flag.
	for _, tc := range []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"relayPort", unsafe.Offsetof(sharedState{}.relayPort), 0},
		{"relayReady", unsafe.Offsetof(sharedState{}.relayReady), 4},
		{"entryCount", unsafe.Offsetof(sharedState{}.entryCount), 8},
		{"dnsPort", unsafe.Offsetof(sharedState{}.dnsPort), 12},
		{"blockUDP", unsafe.Offsetof(sharedState{}.blockUDP), 16},
		{"blockIPv6", unsafe.Offsetof(sharedState{}.blockIPv6), 20},
		{"fakeDNS", unsafe.Offsetof(sharedState{}.fakeDNS), 24},
		{"fakeSeq", unsafe.Offsetof(sharedState{}.fakeSeq), 28},
		{"fakeClock", unsafe.Offsetof(sharedState{}.fakeClock), 32},
		{"entrySeq", unsafe.Offsetof(sharedState{}.entrySeq), 36},
		{"entries", unsafe.Offsetof(sharedState{}.entries), 40},
		{"fake", unsafe.Offsetof(sharedState{}.fake), 139304},
	} {
		if tc.got != tc.want {
			t.Errorf("%s offset = %d, want %d", tc.name, tc.got, tc.want)
		}
	}

	// MapEntry: seq is what makes a recycled source port distinguishable from
	// the row it replaced, so its offset is load-bearing too.
	for _, tc := range []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"localPort", unsafe.Offsetof(mapEntry{}.localPort), 0},
		{"origPort", unsafe.Offsetof(mapEntry{}.origPort), 2},
		{"origAddr", unsafe.Offsetof(mapEntry{}.origAddr), 4},
		{"origHost", unsafe.Offsetof(mapEntry{}.origHost), 8},
		{"inUse", unsafe.Offsetof(mapEntry{}.inUse), 264},
		{"seq", unsafe.Offsetof(mapEntry{}.seq), 268},
	} {
		if tc.got != tc.want {
			t.Errorf("mapEntry.%s offset = %d, want %d", tc.name, tc.got, tc.want)
		}
	}

	if got := unsafe.Offsetof(fakeSlot{}.seq); got != 260 {
		t.Errorf("fakeSlot.seq offset = %d, want 260", got)
	}
}

// newTestRelay builds a relay without listeners so the allocator and DNS
// synthesis can be exercised directly.
//
// The shared map gets a real anonymous mutex, not a zero handle: production
// code takes that mutex on every access, so a nil handle would send every test
// down the "cannot lock" failure path and test nothing. CreateMutex with a nil
// name gives an unnamed object that behaves identically without colliding with
// a live relay on the same machine.
func newTestRelay(t *testing.T) *Relay {
	t.Helper()
	mutex, err := windows.CreateMutex(nil, false, nil)
	if err != nil {
		t.Fatalf("create test mutex: %v", err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(mutex) })
	m := &sharedMap{mutex: mutex, state: &sharedState{}}
	return &Relay{shared: m, done: make(chan struct{})}
}

func TestFakeIPIsStableForSameHost(t *testing.T) {
	r := newTestRelay(t)
	a := r.fakeForHost("example.com")
	b := r.fakeForHost("example.com")
	if a == 0 || a != b {
		t.Fatalf("same host must map to one fake IP: %d vs %d", a, b)
	}
}

// lookup must return the newest row for a port, and release must only clear the
// row it was told to clear. Source ports are recycled by the OS, so a release
// keyed on the port alone would delete a mapping that a newer connection had
// just registered, and its traffic would go to whatever the slot held before.
func TestReleaseOnlyClearsMatchingSeq(t *testing.T) {
	r := newTestRelay(t)
	const port = 40001

	if _, ok := r.shared.lookup(port); ok {
		t.Fatal("unexpected mapping before registration")
	}

	// Two registrations for the same port: the second overwrites the first in
	// place, exactly like the hook does on a re-connect.
	r.shared.state.entries[0] = mapEntry{localPort: port, origPort: 80, seq: 10, inUse: 1}

	entry, ok := r.shared.lookup(port)
	if !ok || entry.seq != 10 {
		t.Fatalf("lookup got seq=%d ok=%v, want seq=10", entry.seq, ok)
	}

	// Releasing a stale seq must not touch the current row.
	r.shared.release(port, 9)
	if _, ok := r.shared.lookup(port); !ok {
		t.Fatal("release with a stale seq cleared the live mapping")
	}

	// Releasing the matching seq does clear it.
	r.shared.release(port, 10)
	if _, ok := r.shared.lookup(port); ok {
		t.Fatal("release with the matching seq left the mapping in place")
	}
}

// A recycled port can briefly hold two rows; the newest wins so the relay never
// dials the destination the port used to point at.
func TestLookupPrefersNewestSeq(t *testing.T) {
	r := newTestRelay(t)
	const port = 40002
	r.shared.state.entries[0] = mapEntry{localPort: port, origPort: 80, seq: 3, inUse: 1}
	r.shared.state.entries[1] = mapEntry{localPort: port, origPort: 443, seq: 9, inUse: 1}

	entry, ok := r.shared.lookup(port)
	if !ok {
		t.Fatal("no mapping found")
	}
	if entry.origPort != 443 || entry.seq != 9 {
		t.Fatalf("lookup returned port=%d seq=%d, want the newest (443/9)", entry.origPort, entry.seq)
	}
}

func TestFakeIPWithinBenchmarkRange(t *testing.T) {
	r := newTestRelay(t)
	for _, h := range []string{"a.test", "b.test", "c.test"} {
		ip := readableFake(r.fakeForHost(h))
		if ip == nil || ip[0] != 198 || (ip[1] != 18 && ip[1] != 19) {
			t.Fatalf("%s got %v, outside 198.18.0.0/15", h, ip)
		}
	}
}

func TestFakeTableRingEviction(t *testing.T) {
	r := newTestRelay(t)
	const total = fakeSlots + 500
	for i := 0; i < total; i++ {
		if r.fakeForHost("h"+itoa(i)+".test") == 0 {
			t.Fatalf("allocation failed at %d", i)
		}
	}
	used := 0
	for i := range r.shared.state.fake {
		if r.shared.state.fake[i].inUse != 0 {
			used++
		}
	}
	if used > fakeSlots {
		t.Fatalf("table grew beyond capacity: %d", used)
	}
	if r.fakeForHost("h0.test") == 0 {
		t.Fatal("re-allocation after eviction failed")
	}
	if r.fakeForHost("h"+itoa(total-1)+".test") == 0 {
		t.Fatal("recent host missing")
	}
}

func buildQuery(host string) []byte {
	q := []byte{0xAB, 0xCD, 0x01, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}
	cur := ""
	labels := []string{}
	for _, ch := range host {
		if ch == '.' {
			labels = append(labels, cur)
			cur = ""
			continue
		}
		cur += string(ch)
	}
	labels = append(labels, cur)
	for _, l := range labels {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	return append(q, 0, 0x00, 0x01, 0x00, 0x01)
}

func TestDNSAnswerAQuery(t *testing.T) {
	r := newTestRelay(t)
	resp := r.answerQuery(buildQuery("example.com"))
	if resp == nil {
		t.Fatal("no response")
	}
	if an := binary.BigEndian.Uint16(resp[6:8]); an != 1 {
		t.Fatalf("expected 1 answer, got %d", an)
	}
	ip := net.IPv4(resp[len(resp)-4], resp[len(resp)-3], resp[len(resp)-2], resp[len(resp)-1]).To4()
	if ip == nil || ip[0] != 198 {
		t.Fatalf("answer %v is not a fake IP", ip)
	}
}

func TestDNSAnswerAAAAIsNodata(t *testing.T) {
	r := newTestRelay(t)
	q := buildQuery("example.com")
	q[len(q)-4], q[len(q)-3] = 0, dnsTypeAAAA
	resp := r.answerQuery(q)
	if resp == nil {
		t.Fatal("no response")
	}
	if an := binary.BigEndian.Uint16(resp[6:8]); an != 0 {
		t.Fatalf("AAAA must be NODATA, got %d answers", an)
	}
}

func TestDNSIgnoresMalformed(t *testing.T) {
	r := newTestRelay(t)
	for _, q := range [][]byte{nil, {1, 2, 3}, make([]byte, 12)} {
		if got := r.answerQuery(q); got != nil {
			t.Fatalf("malformed query %v produced a response", q)
		}
	}
}

// A query for a name that is not a valid label sequence must not panic.
func TestDNSHandlesTruncatedQuestion(t *testing.T) {
	r := newTestRelay(t)
	q := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 5, 'a', 'b'}
	if got := r.answerQuery(q); got != nil {
		t.Fatal("truncated question produced a response")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
