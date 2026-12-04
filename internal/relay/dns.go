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
		binary.BigEndian.PutUint32(rr[4:8], 1) // TTL 1s: mappings can be evicted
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
func (r *Relay) fakeForHost(host string) uint32 {
	m := r.shared
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == nil {
		return 0
	}

	for i := range m.state.fake {
		s := &m.state.fake[i]
		if s.inUse != 0 && cString(s.host[:]) == host {
			return s.fake
		}
	}

	idx := int(m.state.ringPos % fakeSlots)
	if idx < 0 {
		idx = 0
	}
	m.state.ringPos++

	m.state.fakeSeq++
	n := int(m.state.fakeSeq) % 131072 // 198.18.0.0/15 holds 131072 addresses
	if n == 0 {
		n = 1
	}
	hostOrder := uint32(198)<<24 | uint32(18+n/65536)<<16 | uint32((n/256)%256)<<8 | uint32(n%256)
	fake := bits.ReverseBytes32(hostOrder)

	s := &m.state.fake[idx]
	s.fake = fake
	copy(s.host[:], host)
	s.seq = uint32(m.state.fakeSeq)
	s.inUse = 1
	return fake
}

// readableFake converts a stored address back to dotted form for logs and tests.
func readableFake(fake uint32) net.IP {
	v := bits.ReverseBytes32(fake)
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).To4()
}
