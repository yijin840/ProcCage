package main

// Local DNS synthesizer.
//
// The hook redirects UDP:53 to this listener instead of letting the query
// reach the system resolver. That covers a pure-Go (`netgo`) resolver, which
// builds DNS packets itself and never calls GetAddrInfoW. The answer is
// synthesised locally: an A query returns a Fake-IP taken from the same table
// the hook uses, AAAA returns NODATA, and anything else returns NODATA as
// well. No packet leaves the machine, so there is no DNS leak.

import (
	"encoding/binary"
	"log"
	"math/bits"
	"net"
	"strings"
)

const dnsTypeA = 1
const dnsTypeAAAA = 28
const dnsTypeOPT = 41
const dnsClassIN = 1

// startDNS opens a UDP socket on the loopback interface and answers queries.
func startDNS() (int, error) {
	addr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return 0, err
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	go dnsLoop(conn)
	log.Printf("[dns] synthesizer listening on 127.0.0.1:%d", port)
	return port, nil
}

func dnsLoop(conn *net.UDPConn) {
	buf := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			log.Printf("[dns] read: %v", err)
			return
		}
		query := make([]byte, n)
		copy(query, buf[:n])
		go func(q []byte, to *net.UDPAddr) {
			resp := answerQuery(q)
			if resp == nil {
				return
			}
			if _, err := conn.WriteToUDP(resp, to); err != nil {
				log.Printf("[dns] write: %v", err)
			}
		}(query, from)
	}
}

// answerQuery parses a single-question query and returns a response, or nil
// when the packet is malformed.
func answerQuery(q []byte) []byte {
	if len(q) < 12 {
		return nil
	}
	qdcount := binary.BigEndian.Uint16(q[4:6])
	if qdcount != 1 {
		return nil
	}
	// Walk the QNAME labels.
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
		if l&0xC0 != 0 { // compression pointer in a question is not valid
			return nil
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

	// Response header: copy the ID, set QR=1, RD=1, RA=1, and the RCODE.
	resp := make([]byte, 0, 512)
	resp = append(resp, q[0], q[1]) // ID
	flags := uint16(0x8000)          // QR
	if q[2]&0x01 != 0 {
		flags |= 0x0100 // copy RD
	}
	flags |= 0x0080 // RA
	// RCODE 0 = NOERROR, 3 = NXDOMAIN
	rcode := uint16(0)
	answerCount := uint16(0)

	if qclass != dnsClassIN {
		rcode = 3
	} else {
		switch qtype {
		case dnsTypeA:
			answerCount = 1
		case dnsTypeAAAA:
			answerCount = 0 // NODATA: no IPv6, client stays on IPv4
		default:
			answerCount = 0
		}
	}
	flags |= rcode & 0x000F

	var hdr [12]byte
	hdr[0] = resp[0]
	hdr[1] = resp[1]
	binary.BigEndian.PutUint16(hdr[2:4], flags)
	binary.BigEndian.PutUint16(hdr[4:6], 1)             // QDCOUNT
	binary.BigEndian.PutUint16(hdr[6:8], answerCount)   // ANCOUNT
	binary.BigEndian.PutUint16(hdr[8:10], 0)            // NSCOUNT
	binary.BigEndian.PutUint16(hdr[10:12], 0)           // ARCOUNT

	out := append([]byte{}, hdr[:]...)
	out = append(out, q[12:questionEnd]...) // echo the question

	if answerCount == 1 && qtype == dnsTypeA {
		fake := fakeForHostRelay(host)
		if fake == 0 {
			// Table full is not expected (ring eviction), but never leak.
			binary.BigEndian.PutUint16(out[6:8], 0)
			return out
		}
		// Answer: name pointer, type A, class IN, TTL 1, RDLENGTH 4, address.
		out = append(out, 0xC0, 0x0C)
		tmp := make([]byte, 10)
		binary.BigEndian.PutUint16(tmp[0:2], dnsTypeA)
		binary.BigEndian.PutUint16(tmp[2:4], dnsClassIN)
		binary.BigEndian.PutUint32(tmp[4:8], 1) // TTL
		binary.BigEndian.PutUint16(tmp[8:10], 4)
		out = append(out, tmp[:]...)
		a := make([]byte, 4)
		// The table holds the address as stored by the hook (htonl result),
		// so the wire bytes come out right with little-endian encoding on a
		// little-endian host.
		binary.LittleEndian.PutUint32(a, fake)
		out = append(out, a...)
		readable := bits.ReverseBytes32(fake)
		log.Printf("[dns] %s A -> fake %d.%d.%d.%d", host,
			(readable>>24)&0xFF, (readable>>16)&0xFF, (readable>>8)&0xFF, readable&0xFF)
	} else if qtype == dnsTypeAAAA {
		log.Printf("[dns] %s AAAA -> NODATA", host)
	}
	return out
}

// fakeForHostRelay returns the fake address for a host, sharing the same
// allocator counters as the hook so both sides agree on the mapping.
func fakeForHostRelay(host string) uint32 {
	if state == nil {
		return 0
	}
	stateMu.Lock()
	defer stateMu.Unlock()

	for i := range state.fake {
		r := &state.fake[i]
		if r.inUse != 0 && cString(r.host[:]) == host {
			return r.fake
		}
	}

	idx := int(state.ringPos % fakeSlots)
	if idx < 0 {
		idx = 0
	}
	state.ringPos++

	state.fakeSeq++
	n := int(state.fakeSeq) % 131072
	if n == 0 {
		n = 1
	}
	// The table stores addresses in network byte order, matching the hook
	// (which writes them straight into sockaddr_in). Convert here so both
	// sides agree; otherwise a fake address reads back byte-swapped.
	hostOrder := uint32(198)<<24 | uint32(18+n/65536)<<16 | uint32((n/256)%256)<<8 | uint32(n%256)
	fake := bits.ReverseBytes32(hostOrder)
	r := &state.fake[idx]
	r.fake = fake
	copy(r.host[:], host)
	r.inUse = 1
	return fake
}
