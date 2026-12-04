package main

import (
	"encoding/binary"
	"math/bits"
	"net"
	"testing"
)

// buildQuery assembles a minimal DNS query for one A record.
func buildQuery(host string) []byte {
	q := make([]byte, 0, 64)
	q = append(q, 0xAB, 0xCD, 0x01, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0)
	for _, label := range splitLabels(host) {
		q = append(q, byte(len(label)))
		q = append(q, label...)
	}
	q = append(q, 0, 0, 0x01, 0x00, 0x01)
	return q
}

func splitLabels(host string) []string {
	var out []string
	cur := ""
	for _, r := range host {
		if r == '.' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func setupState(t *testing.T) {
	t.Helper()
	state = &sharedState{}
	stateMu.Lock()
	state.fakeSeq = 0
	state.ringPos = 0
	stateMu.Unlock()
}

func TestFakeIPIsStableForSameHost(t *testing.T) {
	setupState(t)
	a := fakeForHostRelay("example.com")
	b := fakeForHostRelay("example.com")
	if a == 0 || a != b {
		t.Fatalf("same host must map to one fake IP: %d vs %d", a, b)
	}
}

func TestFakeIPWithinBenchmarkRange(t *testing.T) {
	setupState(t)
	for _, h := range []string{"a.test", "b.test", "c.test"} {
		fake := fakeForHostRelay(h)
		// The table stores the htonl form; convert back for readability.
		v := bits.ReverseBytes32(fake)
		b := []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
		if b[0] != 198 || (b[1] != 18 && b[1] != 19) {
			t.Fatalf("%s got %d.%d.%d.%d, outside 198.18.0.0/15", h, b[0], b[1], b[2], b[3])
		}
	}
}

// The table is fixed size; filling it beyond capacity must overwrite the
// oldest entries rather than grow without bound or fail.
func TestFakeTableRingEviction(t *testing.T) {
	setupState(t)

	const total = fakeSlots + 500
	for i := 0; i < total; i++ {
		host := "h" + itoa(i) + ".test"
		if fakeForHostRelay(host) == 0 {
			t.Fatalf("allocation failed at %d", i)
		}
	}

	used := 0
	for i := range state.fake {
		if state.fake[i].inUse != 0 {
			used++
		}
	}
	if used > fakeSlots {
		t.Fatalf("table grew beyond capacity: %d", used)
	}

	// An early host should have been evicted; a recent one must still resolve.
	if fakeForHostRelay("h0.test") == 0 {
		t.Fatal("re-allocation after eviction failed")
	}
	if fakeForHostRelay("h"+itoa(total-1)+".test") == 0 {
		t.Fatal("recent host missing")
	}
}

func TestDNSAnswerAQuery(t *testing.T) {
	setupState(t)
	resp := answerQuery(buildQuery("example.com"))
	if resp == nil {
		t.Fatal("no response")
	}
	if binary.BigEndian.Uint16(resp[6:8]) != 1 {
		t.Fatalf("expected 1 answer, got %d", binary.BigEndian.Uint16(resp[6:8]))
	}
	// Last four bytes are the address.
	ip := net.IPv4(resp[len(resp)-4], resp[len(resp)-3], resp[len(resp)-2], resp[len(resp)-1]).To4()
	if ip == nil || ip[0] != 198 {
		t.Fatalf("answer %v not a fake IP", ip)
	}
}

func TestDNSAnswerAAAAIsNodata(t *testing.T) {
	setupState(t)
	q := buildQuery("example.com")
	// Patch QTYPE to AAAA (28).
	q[len(q)-4] = 0
	q[len(q)-3] = 28
	resp := answerQuery(q)
	if resp == nil {
		t.Fatal("no response")
	}
	if an := binary.BigEndian.Uint16(resp[6:8]); an != 0 {
		t.Fatalf("AAAA must return NODATA, got %d answers", an)
	}
}

func TestDNSIgnoresMalformed(t *testing.T) {
	setupState(t)
	for _, q := range [][]byte{nil, {1, 2, 3}, make([]byte, 12)} {
		if got := answerQuery(q); got != nil {
			t.Fatalf("malformed query %v produced a response", q)
		}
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
