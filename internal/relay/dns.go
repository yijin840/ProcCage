package relay

import (
	"encoding/binary"
	"math/bits"
	"net"
	"strings"
)

// Local DNS synthesis.
//
// The hook redirects UDP:53 to this listener instead of letting the query reach
// the system resolver. That covers a pure-Go resolver, which builds DNS packets
// itself and never calls GetAddrInfoW. Answers are synthesised locally: an A
// query returns a Fake-IP from the same table the hook uses, AAAA and every
// other type return NODATA. No packet leaves the machine, so there is no DNS
// leak even when the upstream is down.
const (
	dnsTypeA    = 1
	dnsTypeAAAA = 28
	dnsClassIN  = 1
	// fakeTTL is how long a client may cache a synthesised A record. It is
	// matched to how long a table row actually survives: an entry is only
	// recycled once 4096 other names have been resolved, so a 1s TTL would make
	// clients re-resolve constantly for no correctness gain, and each repeat
	// costs a full scan of the slot array.
	fakeTTL = 60
)

func (r *Relay) dnsLoop(conn *net.UDPConn) {
	buf := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-r.done:
				return
			default:
			}
			continue
		}
		query := make([]byte, n)
		copy(query, buf[:n])
		go func(q []byte, to *net.UDPAddr) {
			if resp := r.answerQuery(q); resp != nil {
				_, _ = conn.WriteToUDP(resp, to)
			}
		}(query, from)
	}
}

// answerQuery parses a single-question query and returns a response, or nil
// when the packet is malformed.
func (r *Relay) answerQuery(q []byte) []byte {
	if len(q) < 12 {
		return nil
	}
	if binary.BigEndian.Uint16(q[4:6]) != 1 {
		return nil
	}

	off := 12
	var labels []string
	for {
		if off >= len(q) {
			return nil
		}
		l := int(q[off])
		if l == 0 {
			off++
			break
		}
		if l&0xC0 != 0 {
			return nil // compression pointers are not valid in a question
		}
		off++
		if off+l > len(q) {
			return nil
		}
		labels = append(labels, string(q[off:off+l]))
		off += l
	}
	if off+4 > len(q) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(q[off : off+2])
	qclass := binary.BigEndian.Uint16(q[off+2 : off+4])
	questionEnd := off + 4

	host := strings.ToLower(strings.Join(labels, "."))

	flags := uint16(0x8000) // QR
	if q[2]&0x01 != 0 {
		flags |= 0x0100 // copy RD
	}
	flags |= 0x0080 // RA

	rcode := uint16(0)
	answerCount := uint16(0)
	switch {
	case qclass != dnsClassIN:
		rcode = 3 // NXDOMAIN
	case qtype == dnsTypeA:
		answerCount = 1
	}
	flags |= rcode & 0x000F

	hdr := make([]byte, 12)
	hdr[0], hdr[1] = q[0], q[1]
	binary.BigEndian.PutUint16(hdr[2:4], flags)
	binary.BigEndian.PutUint16(hdr[4:6], 1)
	binary.BigEndian.PutUint16(hdr[6:8], answerCount)

	out := append([]byte{}, hdr...)
	out = append(out, q[12:questionEnd]...)

	if answerCount == 1 && qtype == dnsTypeA {
		fake := r.fakeForHost(host)
		if fake == 0 {
			// Never fall through to a real answer if the table is unusable.
			binary.BigEndian.PutUint16(out[6:8], 0)
			return out
		}
		out = append(out, 0xC0, 0x0C) // name pointer to the question
		rr := make([]byte, 10)
		binary.BigEndian.PutUint16(rr[0:2], dnsTypeA)
		binary.BigEndian.PutUint16(rr[2:4], dnsClassIN)
		// TTL matches the lifetime the table actually provides. A Fake-IP stays
		// valid until 4096 distinct names have been seen, so a very short TTL
		// only makes clients re-query constantly: each repeat walks the whole
		// slot array and, once the table is full, can recycle the row a pending
		// connection is about to use. 60s is short enough that a recycled entry
		// is refreshed soon after, and long enough that a page load does not
		// re-resolve every host repeatedly.
		binary.BigEndian.PutUint32(rr[4:8], fakeTTL)
		binary.BigEndian.PutUint16(rr[8:10], 4)
		out = append(out, rr...)
		a := make([]byte, 4)
		// The table stores the address as the hook does (htonl form), so the
		// wire bytes come out right with little-endian encoding here.
		binary.LittleEndian.PutUint32(a, fake)
		out = append(out, a...)
	}
	return out
}

// fakeForHost returns the fake address for a host, sharing the allocator
// counters with the hook so both sides agree on the mapping.
//
// Eviction is least-recently-used, matching the hook: a hit bumps the entry's
// sequence, and a new mapping takes the first free slot or the entry with the
// smallest sequence. A blind ring cursor would overwrite whatever slot came
// next, which after a burst of lookups for other names can be the row just
// handed to a connection that has not connected yet; the hook would then find
// no hostname for the address and the relay would dial a bare 198.18.x.x.
func (r *Relay) fakeForHost(host string) uint32 {
	if host == "" || len(host) >= 255 {
		return 0
	}
	m := r.shared
	if !m.lockShared() {
		return 0
	}
	defer m.unlockShared()
	if m.state == nil {
		return 0
	}

	for i := range m.state.fake {
		s := &m.state.fake[i]
		if s.inUse != 0 && cString(s.host[:]) == host {
			s.seq = uint32(m.state.fakeClock + 1)
			m.state.fakeClock++
			return s.fake
		}
	}

	// Free slot first, otherwise the least recently used row.
	idx := -1
	for i := range m.state.fake {
		if m.state.fake[i].inUse == 0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		oldest := uint32(0)
		for i := range m.state.fake {
			if idx < 0 || m.state.fake[i].seq < oldest {
				oldest = m.state.fake[i].seq
				idx = i
			}
		}
	}
	if idx < 0 {
		return 0
	}

	// Unsigned arithmetic: the counter is a signed int32 in the shared block
	// and wraps negative in a long-running process, which would otherwise feed
	// a negative value into the address computation below.
	m.state.fakeSeq++
	seq := uint32(m.state.fakeSeq)
	n := seq % 131072 // 198.18.0.0/15 holds 131072 addresses
	if n == 0 {
		n = 1 // 198.18.0.0 itself is never handed out
	}
	hostOrder := uint32(198)<<24 | uint32(18+n/65536)<<16 | uint32((n/256)%256)<<8 | uint32(n%256)
	fake := bits.ReverseBytes32(hostOrder)

	s := &m.state.fake[idx]
	s.fake = fake
	for i := range s.host {
		s.host[i] = 0
	}
	copy(s.host[:], host)
	m.state.fakeClock++
	s.seq = uint32(m.state.fakeClock)
	s.inUse = 1
	return fake
}

// readableFake converts a stored address back to dotted form for logs and tests.
func readableFake(fake uint32) net.IP {
	v := bits.ReverseBytes32(fake)
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).To4()
}
