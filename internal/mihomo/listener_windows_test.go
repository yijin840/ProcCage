package mihomo

import (
	"encoding/binary"
	"testing"
)

func TestParseLoopbackListeners(t *testing.T) {
	b := make([]byte, 28)
	binary.LittleEndian.PutUint32(b, 1)
	binary.LittleEndian.PutUint32(b[4:], 2)
	copy(b[8:], []byte{127, 0, 0, 1})
	binary.BigEndian.PutUint16(b[12:], 17898)
	binary.LittleEndian.PutUint32(b[24:], 42)
	owners, err := parseLoopbackListeners(b, 17898)
	if err != nil || len(owners) != 1 || owners[0] != 42 {
		t.Fatalf("owners=%v err=%v", owners, err)
	}
	if owners, err = parseLoopbackListeners(b, 17899); err != nil || len(owners) != 0 {
		t.Fatalf("unexpected owners=%v err=%v", owners, err)
	}
	if _, err = parseLoopbackListeners(b[:10], 17898); err == nil {
		t.Fatal("accepted truncated table")
	}
}
