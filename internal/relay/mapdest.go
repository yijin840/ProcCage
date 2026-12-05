package relay

import "net"

// MapDestination records one destination for a client source port on this
// relay's own shared block.
//
// In production the injected hook owns that table and writes it from inside the
// managed process. A command-line check cannot install the hook, so without this
// the relay would reject every connection as unmapped and the upstream path
// would never be exercised. It is named for that single caller rather than being
// presented as general API.
func (r *Relay) MapDestination(localAddr net.Addr, dest string) error {
	host, portStr, err := net.SplitHostPort(dest)
	if err != nil {
		return err
	}
	port, err := parsePort(portStr)
	if err != nil {
		return err
	}
	_, lport, err := net.SplitHostPort(localAddr.String())
	if err != nil {
		return err
	}
	lp, err := parsePort(lport)
	if err != nil {
		return err
	}
	if !r.shared.lockShared() {
		return errNoSharedMap
	}
	defer r.shared.unlockShared()
	st := r.shared.state
	if st == nil {
		return errNoSharedMap
	}
	for i := 0; i < maxEntries; i++ {
		e := &st.entries[i]
		if e.inUse != 0 {
			continue
		}
		e.localPort = lp
		e.origPort = port
		e.inUse = 1
		st.entrySeq++
		e.seq = uint32(st.entrySeq)
		if ip := net.ParseIP(host); ip != nil {
			v4 := ip.To4()
			if v4 == nil {
				return errNoSharedMap
			}
			e.origAddr = uint32(v4[0]) | uint32(v4[1])<<8 | uint32(v4[2])<<16 | uint32(v4[3])<<24
		} else {
			copy(e.origHost[:], host)
		}
		return nil
	}
	return errNoSharedMap
}