// Author / Agent: Antigravity (Gemini 4 Neon)
package network

import (
	"bufio"
	"bytes"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"runtime"
	"testing"

	"github.com/sijms/go-ora/v2/configurations"
	"github.com/sijms/go-ora/v2/trace"
)

var testSentinel = []byte{0xDE, 0xAD, 0xBE, 0xEF}

func encodeSmallChunksCLR(payload []byte, chunkSize int, trailing []byte) []byte {
	var buf bytes.Buffer
	buf.WriteByte(0xFE)
	for off := 0; off < len(payload); off += chunkSize {
		end := off + chunkSize
		if end > len(payload) {
			end = len(payload)
		}
		n := end - off
		buf.WriteByte(byte(n))
		buf.Write(payload[off:end])
	}
	buf.WriteByte(0x00)
	buf.Write(trailing)
	return buf.Bytes()
}

func encodeBigChunksCLR(payload []byte, chunkSize int, trailing []byte) []byte {
	var buf bytes.Buffer
	helper := NewSessionWithInputBufferForDebug(nil)
	buf.WriteByte(0xFE)
	for off := 0; off < len(payload); off += chunkSize {
		end := off + chunkSize
		if end > len(payload) {
			end = len(payload)
		}
		n := end - off
		helper.WriteUint(&buf, uint32(n), 4, true, true)
		buf.Write(payload[off:end])
	}
	buf.WriteByte(0x00)
	buf.Write(trailing)
	return buf.Bytes()
}

func assertSentinel(t *testing.T, sess *Session) {
	t.Helper()
	got, err := sess.GetBytes(len(testSentinel))
	if err != nil {
		t.Fatalf("failed reading trailing sentinel: %v", err)
	}
	if !bytes.Equal(got, testSentinel) {
		t.Fatalf("trailing sentinel = %x, want %x", got, testSentinel)
	}
}

func TestReadClrSmallValuesUnchanged(t *testing.T) {
	// NULL / empty markers leave stream directly at sentinel.
	for _, marker := range []byte{0x00, 0xFD, 0xFF} {
		wire := append([]byte{marker}, testSentinel...)
		sess := NewSessionWithInputBufferForDebug(wire)
		got, err := sess.GetClrLimited(128)
		if err != nil {
			t.Fatalf("marker 0x%02X: unexpected err: %v", marker, err)
		}
		if got != nil {
			t.Fatalf("marker 0x%02X: got %x, want nil", marker, got)
		}
		assertSentinel(t, sess)
	}

	// Single-chunk small value (< 0xFE).
	small := []byte(`{"ok":true,"n":42}`)
	wire := append(append([]byte{byte(len(small))}, small...), testSentinel...)
	sess := NewSessionWithInputBufferForDebug(wire)
	got, err := sess.GetClrLimited(1024)
	if err != nil {
		t.Fatalf("single-chunk err: %v", err)
	}
	if !bytes.Equal(got, small) {
		t.Fatalf("single-chunk got %q, want %q", got, small)
	}
	assertSentinel(t, sess)

	// Multi-chunk small value (1-byte chunk lengths and 4-byte big chunk lengths).
	multi := bytes.Repeat([]byte("abcde"), 60) // 300 bytes
	for _, big := range []bool{false, true} {
		var w []byte
		if big {
			w = encodeBigChunksCLR(multi, 100, testSentinel)
		} else {
			w = encodeSmallChunksCLR(multi, 100, testSentinel)
		}
		s := NewSessionWithInputBufferForDebug(w)
		s.UseBigClrChunks = big
		got, err := s.GetClrLimited(1024)
		if err != nil {
			t.Fatalf("big=%v multi-chunk err: %v", big, err)
		}
		if !bytes.Equal(got, multi) {
			t.Fatalf("big=%v multi-chunk mismatch len=%d", big, len(got))
		}
		assertSentinel(t, s)
	}
}

func TestReadClrOversizedMultiChunkDrainAndSync(t *testing.T) {
	payload := make([]byte, 256*1024)
	for i := range payload {
		payload[i] = byte('a' + (i % 26))
	}

	for _, tc := range []struct {
		name      string
		big       bool
		chunkSize int
		limit     int64
	}{
		{name: "small-chunks-cap-64", big: false, chunkSize: 255, limit: 64},
		{name: "big-chunks-cap-500", big: true, chunkSize: 40000, limit: 500},
		{name: "big-chunks-zero-budget", big: true, chunkSize: 65536, limit: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wire []byte
			if tc.big {
				wire = encodeBigChunksCLR(payload, tc.chunkSize, testSentinel)
			} else {
				wire = encodeSmallChunksCLR(payload, tc.chunkSize, testSentinel)
			}
			sess := NewSessionWithInputBufferForDebug(wire)
			sess.UseBigClrChunks = tc.big

			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			got, err := sess.GetClrLimited(tc.limit)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatalf("GetClrLimited(%d) err: %v", tc.limit, err)
			}
			if int64(len(got)) != tc.limit {
				t.Fatalf("len=%d, want %d", len(got), tc.limit)
			}
			if tc.limit > 0 && !bytes.Equal(got, payload[:tc.limit]) {
				t.Fatalf("prefix mismatch")
			}
			if delta := after.TotalAlloc - before.TotalAlloc; delta > 256*1024 {
				t.Fatalf("TotalAlloc delta=%d exceeds 256 KiB", delta)
			}
			assertSentinel(t, sess)
		})
	}

	// Simulate multi-packet LOB ReadClrInto calls sharing one dst buffer with shrinking remaining budget.
	chunk1 := bytes.Repeat([]byte("A"), 500)
	chunk2 := bytes.Repeat([]byte("B"), 500)
	var wire bytes.Buffer
	wire.Write(encodeBigChunksCLR(chunk1, 200, nil))
	wire.Write(encodeBigChunksCLR(chunk2, 200, testSentinel))

	sess := NewSessionWithInputBufferForDebug(wire.Bytes())
	sess.UseBigClrChunks = true
	var dst bytes.Buffer
	const totalCap int64 = 650
	if err := sess.ReadClrInto(&dst, totalCap-int64(dst.Len())); err != nil {
		t.Fatalf("first ReadClrInto: %v", err)
	}
	if err := sess.ReadClrInto(&dst, totalCap-int64(dst.Len())); err != nil {
		t.Fatalf("second ReadClrInto: %v", err)
	}
	want := append(append([]byte(nil), chunk1...), chunk2[:150]...)
	if !bytes.Equal(dst.Bytes(), want) {
		t.Fatalf("combined len=%d, want %d", dst.Len(), len(want))
	}
	assertSentinel(t, sess)
}

func TestReadClrBoundaryExactAtLimit(t *testing.T) {
	// Single-chunk boundaries around limit.
	for _, limit := range []int64{1, 16, 200} {
		for _, delta := range []int{-1, 0, 1} {
			sz := int(limit) + delta
			if sz <= 0 || sz >= 0xFD {
				continue
			}
			data := bytes.Repeat([]byte("x"), sz)
			wire := append(append([]byte{byte(sz)}, data...), testSentinel...)
			sess := NewSessionWithInputBufferForDebug(wire)
			got, err := sess.GetClrLimited(limit)
			if err != nil {
				t.Fatalf("single limit=%d sz=%d err=%v", limit, sz, err)
			}
			wantLen := sz
			if int64(wantLen) > limit {
				wantLen = int(limit)
			}
			if len(got) != wantLen || !bytes.Equal(got, data[:wantLen]) {
				t.Fatalf("single limit=%d sz=%d got len=%d want %d", limit, sz, len(got), wantLen)
			}
			assertSentinel(t, sess)
		}
	}

	// Multi-chunk boundaries around chunk size and internal 32 KiB drainStep.
	const drainStep = 32 * 1024
	for _, tc := range []struct {
		name      string
		big       bool
		chunkSize int
		totalLen  int
		limit     int64
	}{
		{name: "exact-chunk-boundary", big: false, chunkSize: 100, totalLen: 300, limit: 300},
		{name: "one-below-chunk-boundary", big: false, chunkSize: 100, totalLen: 300, limit: 299},
		{name: "one-above-first-chunk", big: false, chunkSize: 100, totalLen: 300, limit: 101},
		{name: "drainStep-minus-1", big: true, chunkSize: 40000, totalLen: 40000, limit: drainStep - 1},
		{name: "drainStep-exact", big: true, chunkSize: 40000, totalLen: 40000, limit: drainStep},
		{name: "drainStep-plus-1", big: true, chunkSize: 40000, totalLen: 40000, limit: drainStep + 1},
		{name: "big-chunk-exact-at-limit", big: true, chunkSize: 40000, totalLen: 80000, limit: 80000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, tc.totalLen)
			for i := range data {
				data[i] = byte(i % 251)
			}
			var wire []byte
			if tc.big {
				wire = encodeBigChunksCLR(data, tc.chunkSize, testSentinel)
			} else {
				wire = encodeSmallChunksCLR(data, tc.chunkSize, testSentinel)
			}
			sess := NewSessionWithInputBufferForDebug(wire)
			sess.UseBigClrChunks = tc.big
			got, err := sess.GetClrLimited(tc.limit)
			if err != nil {
				t.Fatalf("err=%v", err)
			}
			wantLen := tc.totalLen
			if int64(wantLen) > tc.limit {
				wantLen = int(tc.limit)
			}
			if len(got) != wantLen || !bytes.Equal(got, data[:wantLen]) {
				t.Fatalf("got len=%d want %d", len(got), wantLen)
			}
			assertSentinel(t, sess)
		})
	}
}

func TestReadClrHugeDeclaredLengthNoHugeAllocAndBadConn(t *testing.T) {
	// 1) Server declares 0x7fffffff-byte chunk in big-CLR mode with only 16 bytes on the wire.
	// Must NOT allocate 2 GiB, must NOT panic, and must return driver.ErrBadConn.
	wireHugeChunk := []byte{
		0xFE,                   // chunked CLR
		0x04,                   // 4-byte compressed int length
		0x7F, 0xFF, 0xFF, 0xFF, // 0x7fffffff (2 GiB)
		'a', 'b', 'c', 'd',
	}
	sess := NewSessionWithInputBufferForDebug(wireHugeChunk)
	sess.UseBigClrChunks = true

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := sess.GetClrLimited(64)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("expected error for truncated 0x7fffffff chunk, got nil")
	}
	if !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("expected driver.ErrBadConn for mid-CLR desync, got %v", err)
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 1024*1024 {
		t.Fatalf("allocated %d bytes on huge declared chunk length, want < 1 MiB", delta)
	}

	// 2) Negative compressed chunk length (-5) and >uint32 chunk length (0x100000000)
	// must be rejected as driver.ErrBadConn rather than silently terminating the CLR.
	malformed := []struct {
		name string
		wire []byte
	}{
		{name: "negative-chunk-len", wire: []byte{0xFE, 0x81, 0x05, 'a', 'b', 'c', 'd', 'e'}},
		{name: "gt-uint32-chunk-len", wire: []byte{0xFE, 0x05, 0x01, 0x00, 0x00, 0x00, 0x00}},
		{name: "truncated-single-chunk", wire: []byte{0x10, 'a', 'b', 'c'}},
		{name: "missing-chunk-terminator", wire: []byte{0xFE, 0x01, 0x02, 'a', 'b'}},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			for _, limited := range []bool{true, false} {
				s := NewSessionWithInputBufferForDebug(tc.wire)
				s.UseBigClrChunks = true
				var e error
				if limited {
					_, e = s.GetClrLimited(64)
				} else {
					_, e = s.GetClr()
				}
				if e == nil {
					t.Fatalf("limited=%v: expected error, got nil", limited)
				}
				if !errors.Is(e, driver.ErrBadConn) {
					t.Fatalf("limited=%v: expected driver.ErrBadConn, got %v", limited, e)
				}
			}
		})
	}

	// 3) Huge maxBytes (0x7fffffff and math.MaxInt64) with a 40 KiB payload must NOT pre-allocate maxBytes.
	small40K := bytes.Repeat([]byte("z"), 40*1024)
	wire40K := encodeBigChunksCLR(small40K, 40*1024, testSentinel)
	for _, hugeLimit := range []int64{0x7fffffff, math.MaxInt64} {
		s := NewSessionWithInputBufferForDebug(wire40K)
		s.UseBigClrChunks = true
		runtime.GC()
		runtime.ReadMemStats(&before)
		got, err := s.GetClrLimited(hugeLimit)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("hugeLimit=%d err=%v", hugeLimit, err)
		}
		if !bytes.Equal(got, small40K) {
			t.Fatalf("hugeLimit=%d len=%d want %d", hugeLimit, len(got), len(small40K))
		}
		if delta := after.TotalAlloc - before.TotalAlloc; delta > 1024*1024 {
			t.Fatalf("hugeLimit=%d allocated %d bytes for 40 KiB payload, want < 1 MiB", hugeLimit, delta)
		}
		assertSentinel(t, s)
	}
}

func TestReadBoundsAndPacketHeaderLengthChecks(t *testing.T) {
	// Session.read must reject negative and overflowing lengths without panicking.
	sess := NewSessionWithInputBufferForDebug([]byte{1, 2, 3, 4})
	if _, err := sess.read(-1); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("read(-1) err=%v, want driver.ErrBadConn", err)
	}
	sess.index = 2
	if _, err := sess.read(math.MaxInt); err == nil {
		t.Fatal("read(math.MaxInt) expected error, got nil")
	}

	// wrapDesyncErr must preserve ErrConnReset (query cancel marker recovery).
	if err := wrapDesyncErr(ErrConnReset); !errors.Is(err, ErrConnReset) || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("wrapDesyncErr(ErrConnReset) = %v, want bare ErrConnReset", err)
	}

	// Malformed TNS packet headers (length < 8 underflow, length = 0x7fffffff huge) must be rejected
	// BEFORE readAll allocates any payload buffer.
	for _, tc := range []struct {
		name      string
		packetLen uint32
	}{
		{name: "underflow-lt-8", packetLen: 4},
		{name: "huge-0x7fffffff", packetLen: 0x7fffffff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer func() { _ = server.Close() }()
			defer func() { _ = client.Close() }()

			hdr := make([]byte, 8)
			binary.BigEndian.PutUint32(hdr[0:4], tc.packetLen)
			hdr[4] = byte(DATA)
			go func() {
				_, _ = server.Write(hdr)
				_ = server.Close()
			}()

			cfg := &configurations.ConnectionConfig{
				SessionInfo: configurations.SessionInfo{
					SessionDataUnitSize:   0x200000,
					TransportDataUnitSize: 0x200000,
				},
			}
			s := NewSession(cfg, trace.NilTracer())
			s.Context.handshakeComplete = true
			s.Context.Version = 317
			s.conn = client
			s.reader = bufio.NewReaderSize(client, 64)

			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err := s.readPacketData()
			runtime.ReadMemStats(&after)

			if err == nil {
				t.Fatalf("expected error for packetLen=0x%x, got nil", tc.packetLen)
			}
			if !errors.Is(err, driver.ErrBadConn) {
				t.Fatalf("expected driver.ErrBadConn for packetLen=0x%x, got %v", tc.packetLen, err)
			}
			if delta := after.TotalAlloc - before.TotalAlloc; delta > 1024*1024 {
				t.Fatalf("allocated %d bytes for malformed packetLen=0x%x, want < 1 MiB", delta, tc.packetLen)
			}
		})
	}
}

func buildTNSDataPacketForTest(payload []byte) []byte {
	pktLen := uint32(10 + len(payload))
	pkt := make([]byte, pktLen)
	binary.BigEndian.PutUint32(pkt[0:4], pktLen)
	pkt[4] = byte(DATA)
	copy(pkt[10:], payload)
	return pkt
}

func TestGetClrStrictMultiPacketOversizedAndGeneralCap(t *testing.T) {
	// 1) Multi-packet oversized locator (64 separate 32 KiB TNS DATA packets = 2 MiB > MaxLobLocatorBytes 64 KiB)
	// must fail immediately with driver.ErrBadConn once the 64 KiB cap is crossed, without reading or
	// accumulating the remaining packets.
	t.Run("multi-packet-oversized-locator", func(t *testing.T) {
		server, client := net.Pipe()
		defer func() { _ = server.Close() }()
		defer func() { _ = client.Close() }()

		const (
			numPackets = 64
			chunkLen   = 32 * 1024
		)
		chunkPayload := bytes.Repeat([]byte("L"), chunkLen)
		helper := NewSessionWithInputBufferForDebug(nil)
		var lenPrefix bytes.Buffer
		helper.WriteUint(&lenPrefix, uint32(chunkLen), 4, true, true)

		// Pre-build packets so server goroutine allocations do not skew MemStats.
		var firstBody, midBody bytes.Buffer
		firstBody.WriteByte(0xFE)
		firstBody.Write(lenPrefix.Bytes())
		firstBody.Write(chunkPayload)
		midBody.Write(lenPrefix.Bytes())
		midBody.Write(chunkPayload)
		firstPkt := buildTNSDataPacketForTest(firstBody.Bytes())
		midPkt := buildTNSDataPacketForTest(midBody.Bytes())

		var sent int32
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = server.Close() }()
			for i := 0; i < numPackets; i++ {
				pkt := midPkt
				if i == 0 {
					pkt = firstPkt
				}
				if _, err := server.Write(pkt); err != nil {
					return
				}
				sent++
			}
		}()

		sess := NewSessionWithConnForDebug(client, nil)
		sess.UseBigClrChunks = true

		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := sess.GetClrStrict(MaxLobLocatorBytes)
		runtime.ReadMemStats(&after)
		_ = client.Close()
		<-done

		if err == nil {
			t.Fatal("expected error for multi-packet oversized locator, got nil")
		}
		if !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("oversized locator err=%v, want driver.ErrBadConn", err)
		}
		if sent >= 10 {
			t.Fatalf("oversized locator read %d of %d packets, expected fail-fast after crossing 64 KiB", sent, numPackets)
		}
		if delta := after.TotalAlloc - before.TotalAlloc; delta > 1024*1024 {
			t.Fatalf("oversized locator allocated %d bytes for 2 MiB multi-packet stream, want < 1 MiB", delta)
		}
	})

	// 2) Multi-packet locator at exact MaxLobLocatorBytes succeeds and stays aligned at sentinel.
	t.Run("multi-packet-exact-locator-limit", func(t *testing.T) {
		server, client := net.Pipe()
		defer func() { _ = server.Close() }()
		defer func() { _ = client.Close() }()

		const chunkLen = 32 * 1024
		full := make([]byte, MaxLobLocatorBytes)
		for i := range full {
			full[i] = byte(i % 251)
		}
		helper := NewSessionWithInputBufferForDebug(nil)
		var lenPrefix bytes.Buffer
		helper.WriteUint(&lenPrefix, uint32(chunkLen), 4, true, true)

		go func() {
			defer func() { _ = server.Close() }()
			var p1 bytes.Buffer
			p1.WriteByte(0xFE)
			p1.Write(lenPrefix.Bytes())
			p1.Write(full[:chunkLen])
			_, _ = server.Write(buildTNSDataPacketForTest(p1.Bytes()))

			var p2 bytes.Buffer
			p2.Write(lenPrefix.Bytes())
			p2.Write(full[chunkLen:])
			p2.WriteByte(0x00)
			p2.Write(testSentinel)
			_, _ = server.Write(buildTNSDataPacketForTest(p2.Bytes()))
		}()

		sess := NewSessionWithConnForDebug(client, nil)
		sess.UseBigClrChunks = true
		got, err := sess.GetClrStrict(MaxLobLocatorBytes)
		if err != nil {
			t.Fatalf("exact limit locator err=%v", err)
		}
		if !bytes.Equal(got, full) {
			t.Fatalf("exact limit locator mismatch: got len=%d want %d", len(got), len(full))
		}
		assertSentinel(t, sess)
	})

	// 3) General GetClr and GetFixedClr cap via Session.MaxClrBytes.
	t.Run("general-getclr-and-fixedclr-cap", func(t *testing.T) {
		const capBytes = 8 * 1024
		okPayload := bytes.Repeat([]byte("k"), capBytes)
		sOK := NewSessionWithInputBufferForDebug(encodeBigChunksCLR(okPayload, 4096, testSentinel))
		sOK.UseBigClrChunks = true
		sOK.MaxClrBytes = capBytes
		got, err := sOK.GetClr()
		if err != nil || !bytes.Equal(got, okPayload) {
			t.Fatalf("GetClr at cap: len=%d err=%v", len(got), err)
		}
		assertSentinel(t, sOK)

		overPayload := bytes.Repeat([]byte("o"), capBytes+1)
		sOver := NewSessionWithInputBufferForDebug(encodeBigChunksCLR(overPayload, 4096, testSentinel))
		sOver.UseBigClrChunks = true
		sOver.MaxClrBytes = capBytes
		if _, err := sOver.GetClr(); !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("GetClr over cap err=%v, want driver.ErrBadConn", err)
		}

		// GetFixedClr must reject declared size > MaxClrBytes before reading/allocating.
		fixedHuge := []byte{0xFE, 0x7F, 0xFF, 0xFF, 0xFF, 'a', 'b'}
		sFixed := NewSessionWithInputBufferForDebug(fixedHuge)
		sFixed.MaxClrBytes = capBytes
		if _, err := sFixed.GetFixedClr(); !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("GetFixedClr huge err=%v, want driver.ErrBadConn", err)
		}
	})
}

func TestWireFramingErrorsReturnBadConn(t *testing.T) {
	// Compressed integer width > 8 (positive 0x09 and negative 0x89), fixed invalid width, truncated int.
	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{
			name: "getint64-compressed-width-gt-8",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{0x09, 1, 2, 3}).GetInt64(8, true, true)
				return err
			},
		},
		{
			name: "getint-compressed-neg-width-gt-8",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{0x89, 1, 2, 3}).GetInt(4, true, true)
				return err
			},
		},
		{
			name: "getint64-fixed-width-gt-8",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug(make([]byte, 16)).GetInt64(9, false, true)
				return err
			},
		},
		{
			name: "getint64-negative-width",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{1, 2}).GetInt64(-1, false, true)
				return err
			},
		},
		{
			name: "getint64-truncated-bytes",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{0x04, 0x01, 0x02}).GetInt64(4, true, true)
				return err
			},
		},
		{
			name: "getdlc-compressed-width-gt-8",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{0x09}).GetDlc()
				return err
			},
		},
		{
			name: "getdlc-negative-length",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{0x81, 0x05}).GetDlc()
				return err
			},
		},
		{
			name: "getdlc-truncated-body",
			fn: func() error {
				_, err := NewSessionWithInputBufferForDebug([]byte{0x01, 0x04, 0x04, 'a', 'b'}).GetDlc()
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil || !errors.Is(err, driver.ErrBadConn) {
				t.Fatalf("%s: err=%v, want driver.ErrBadConn", tc.name, err)
			}
		})
	}

	// Packet-level framing failures over a pipe.
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{
			name: "truncated-packet-payload",
			raw: func() []byte {
				b := make([]byte, 12)
				binary.BigEndian.PutUint32(b[0:4], 100) // declares 100 bytes, only 12 sent
				b[4] = byte(DATA)
				return b
			}(),
		},
		{
			name: "short-data-packet-lt-10",
			raw: func() []byte {
				b := make([]byte, 9)
				binary.BigEndian.PutUint32(b[0:4], 9)
				b[4] = byte(DATA)
				return b
			}(),
		},
		{
			name: "malformed-marker-packet",
			raw: func() []byte {
				b := make([]byte, 9)
				binary.BigEndian.PutUint32(b[0:4], 9)
				b[4] = byte(MARKER)
				return b
			}(),
		},
		{
			name: "unsupported-packet-type",
			raw: func() []byte {
				b := make([]byte, 10)
				binary.BigEndian.PutUint32(b[0:4], 10)
				b[4] = 0x7F
				return b
			}(),
		},
		{
			name: "malformed-accept-packet",
			raw: func() []byte {
				b := make([]byte, 32)
				binary.BigEndian.PutUint32(b[0:4], 32)
				b[4] = byte(ACCEPT)
				return b
			}(),
		},
		{
			name: "abnormal-refuse-packet-during-read",
			raw: func() []byte {
				b := make([]byte, 12)
				binary.BigEndian.PutUint32(b[0:4], 12)
				b[4] = byte(REFUSE)
				return b
			}(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer func() { _ = server.Close() }()
			defer func() { _ = client.Close() }()
			go func() {
				_, _ = server.Write(tc.raw)
				_ = server.Close()
			}()
			sess := NewSessionWithConnForDebug(client, nil)
			_, err := sess.GetByte()
			if err == nil || !errors.Is(err, driver.ErrBadConn) {
				t.Fatalf("%s: err=%v, want driver.ErrBadConn", tc.name, err)
			}
		})
	}
}
