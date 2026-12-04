package relay

import (
	"encoding/binary"
	"net"
	"testing"
	"unsafe"
)

// The hook writes this block from C. Any change to field order, size or
// alignment silently corrupts the destination lookup, so the layout is pinned
// here against the values measured from the C struct.
func TestSharedLayoutMatchesHook(t *testing.T) {
	if got := unsafe.Sizeof(mapEntry{}); got != 268 {
		t.Fatalf("mapEntry size = %d, want 268", got)
	}
	if got := unsafe.Sizeof(fakeSlot{}); got != 268 {
		t.Fatalf("fakeSlot size = %d, want 268", got)
	}
	// Measured from the compiled C struct (sizeof(SharedState) == 1234980).
	if got := unsafe.Sizeof(sharedState{}); got != 1234980 {
		t.Fatalf("sharedState size = %d, want 1234980", got)
	}
	if got := unsafe.Offsetof(sharedState{}.relayReady); got != 4 {
		t.Fatalf("relayReady offset = %d, want 4", got)
	}
	if got := unsafe.Offsetof(sharedState{}.dnsPort); got != 12 {
		t.Fatalf("dnsPort offset = %d, want 12", got)
	}
	if got := unsafe.Offsetof(sharedState{}.blockUDP); got != 16 {
		t.Fatalf("blockUDP offset = %d, want 16", got)
	}
	if got := unsafe.Offsetof(sharedState{}.fakeDNS); got != 24 {
		t.Fatalf("fakeDNS offset = %d, want 24", got)
	}
	if got := unsafe.Offsetof(sharedState{}.fakeSeq); got != 28 {
		t.Fatalf("fakeSeq offset = %d, want 28", got)
	}
	if got := unsafe.Offsetof(sharedState{}.ringPos); got != 32 {
		t.Fatalf("ringPos offset = %d, want 32", got)
	}
	if got := unsafe.Offsetof(sharedState{}.entries); got != 36 {
		t.Fatalf("entries offset = %d, want 36", got)
	}
	if got := unsafe.Offsetof(sharedState{}.fake); got != 137252 {
		t.Fatalf("fake offset = %d, want 137252", got)
	}
}

// newTestRelay builds a relay without listeners so the allocator and DNS
// synthesis can be exercised directly.
func newTestRelay(t *testing.T) *Relay {
	t.Helper()
	m := &sharedMap{state: &sharedState{}}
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
