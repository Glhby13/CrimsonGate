// Author / Agent: Claude Code (claude-opus-5-5)
package network

import (
	"encoding/binary"
	"testing"
)

// Regression: reconAddStart+reconAddLen computed in uint16 could wrap and
// bypass the bounds check, panicking on slice out of range.
func TestAcceptPacketReconAddrUint16WrapNoPanic(t *testing.T) {
	data := make([]byte, 40)
	binary.BigEndian.PutUint16(data[0:], uint16(len(data)))
	data[4] = byte(ACCEPT)
	binary.BigEndian.PutUint16(data[8:], 314)
	binary.BigEndian.PutUint16(data[20:], 32)     // dataOffset
	binary.BigEndian.PutUint16(data[18:], 8)      // data length == len(buffer)
	binary.BigEndian.PutUint16(data[28:], 0xFFF0) // start
	binary.BigEndian.PutUint16(data[30:], 0x0020) // len -> wraps to 0x0010 in uint16
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic on wrapped recon addr: %v", r)
		}
	}()
	pck := newAcceptPacketFromData(data, nil)
	if pck != nil && pck.sessionCtx.ReconAddr != "" {
		t.Fatalf("expected empty ReconAddr for out-of-range bounds, got %q", pck.sessionCtx.ReconAddr)
	}
}

// Regression: REFUSE 12+dataLen computed in uint16 wrapped (dataLen=65535 -> 11)
// and sliced [12:11]. Out-of-range data must yield nil (readPacket -> ErrBadConn).
func TestRefusePacketDataLenUint16WrapNoPanic(t *testing.T) {
	data := make([]byte, 12)
	binary.BigEndian.PutUint16(data[0:], 12)
	data[4] = byte(REFUSE)
	binary.BigEndian.PutUint16(data[10:], 0xFFFF)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic on wrapped REFUSE length: %v", r)
		}
	}()
	if pck := newRefusePacketFromData(data); pck != nil {
		t.Fatalf("expected nil for out-of-range REFUSE data length")
	}
	ok := append(make([]byte, 12), []byte("ORA-12514")...)
	binary.BigEndian.PutUint16(ok[10:], 9)
	pck := newRefusePacketFromData(ok)
	if pck == nil || pck.message != "ORA-12514" {
		t.Fatalf("valid REFUSE message not parsed: %+v", pck)
	}
}

func TestAcceptPacketReconAddrExactEndAccepted(t *testing.T) {
	data := make([]byte, 40)
	binary.BigEndian.PutUint16(data[0:], uint16(len(data)))
	data[4] = byte(ACCEPT)
	binary.BigEndian.PutUint16(data[8:], 314)
	binary.BigEndian.PutUint16(data[20:], 32)
	binary.BigEndian.PutUint16(data[18:], 8)
	copy(data[36:], "ADDR")
	binary.BigEndian.PutUint16(data[28:], 36)
	binary.BigEndian.PutUint16(data[30:], 4)
	pck := newAcceptPacketFromData(data, nil)
	if pck == nil || pck.sessionCtx.ReconAddr != "ADDR" {
		t.Fatalf("exact-end recon addr not accepted: %+v", pck)
	}
}
