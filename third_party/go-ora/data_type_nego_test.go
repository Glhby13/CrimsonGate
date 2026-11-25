package go_ora

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"testing"

	"github.com/sijms/go-ora/v2/configurations"
	"github.com/sijms/go-ora/v2/network"
)

func TestBuildTypeNegoAdvertisesLongPassword(t *testing.T) {
	const (
		o5LogonNP          = 0x02
		o5Logon            = 0x08
		o7Logon            = 0x20
		o8LongIdentifier   = 0x40
		o9LongPassword     = 0x80
		wantLogonTypesByte = o5LogonNP | o5Logon | o7Logon | o8LongIdentifier | o9LongPassword
	)
	nego := &TCPNego{
		ServerCompileTimeCaps: make([]byte, 40),
		ServerRuntimeCaps:     make([]byte, 8),
	}
	dt := buildTypeNego(nego, nil)
	if len(dt.CompileTimeCaps) <= 4 {
		t.Fatalf("CompileTimeCaps too short: %d", len(dt.CompileTimeCaps))
	}
	got := dt.CompileTimeCaps[4]
	if got&o9LongPassword == 0 {
		t.Fatalf("CompileTimeCaps[4]=0x%02X missing O9LOGON_LONG_PASSWORD (0x%02X)", got, o9LongPassword)
	}
	if got != wantLogonTypesByte {
		t.Fatalf("CompileTimeCaps[4]=0x%02X, want 0x%02X", got, wantLogonTypesByte)
	}
}

func TestColumnTypeDatabaseTypeNameJSON(t *testing.T) {
	cols := []ParameterInfo{
		{Name: "JSON_COL", DataType: OCIBlobLocator, IsJson: true},
		{Name: "BLOB_COL", DataType: OCIBlobLocator, IsJson: false},
		{Name: "RAW_COL", DataType: RAW, IsJson: false},
	}
	rs := &ResultSet{cols: &cols}
	if got := rs.ColumnTypeDatabaseTypeName(0); got != "JSON" {
		t.Fatalf("JSON column type = %q, want JSON", got)
	}
	if got := rs.ColumnTypeDatabaseTypeName(1); got != "OCIBlobLocator" {
		t.Fatalf("BLOB column type = %q, want OCIBlobLocator", got)
	}
	if got := rs.ColumnTypeDatabaseTypeName(2); got != "RAW" {
		t.Fatalf("RAW column type = %q, want RAW", got)
	}
}

func TestForEachTempLobBatchThreeBatches(t *testing.T) {
	// Verify 3+ batches cover every index sequentially with no skipped ranges
	// (regression test for start += end skipping indices 50000..74999).
	for _, tc := range []struct {
		total     int
		batchSize int
		wantSizes []int
	}{
		{total: 7, batchSize: 2, wantSizes: []int{2, 2, 2, 1}},
		{total: 60000, batchSize: 25000, wantSizes: []int{25000, 25000, 10000}},
	} {
		locators := make([][]byte, tc.total)
		for i := range locators {
			b := make([]byte, 4)
			binary.BigEndian.PutUint32(b, uint32(i))
			locators[i] = b
		}
		var gotSizes []int
		seen := 0
		forEachTempLobBatch(locators, tc.batchSize, func(batch [][]byte) {
			gotSizes = append(gotSizes, len(batch))
			for _, loc := range batch {
				idx := int(binary.BigEndian.Uint32(loc))
				if idx != seen {
					t.Fatalf("total=%d batchSize=%d: got index %d, want %d", tc.total, tc.batchSize, idx, seen)
				}
				seen++
			}
		})
		if seen != tc.total {
			t.Fatalf("total=%d: saw %d locators, want %d", tc.total, seen, tc.total)
		}
		if len(gotSizes) != len(tc.wantSizes) {
			t.Fatalf("total=%d: got %d batches %v, want %v", tc.total, len(gotSizes), gotSizes, tc.wantSizes)
		}
		for i := range gotSizes {
			if gotSizes[i] != tc.wantSizes[i] {
				t.Fatalf("total=%d batch %d: size=%d, want %d", tc.total, i, gotSizes[i], tc.wantSizes[i])
			}
		}
	}
}

func TestMaxJsonBytesConfigAndReadDataCap(t *testing.T) {
	cfg, err := configurations.ParseConfig("oracle://u:p@localhost:1521/FREEPDB1?MAX+JSON+BYTES=1048577")
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}
	if cfg.MaxJsonBytes != 1048577 {
		t.Fatalf("MaxJsonBytes = %d, want 1048577", cfg.MaxJsonBytes)
	}
	defCfg, err := configurations.ParseConfig("oracle://u:p@localhost:1521/FREEPDB1")
	if err != nil {
		t.Fatalf("ParseConfig default failed: %v", err)
	}
	if defCfg.MaxJsonBytes != 0 {
		t.Fatalf("default MaxJsonBytes = %d, want 0", defCfg.MaxJsonBytes)
	}

	payload := bytes.Repeat([]byte("a"), 20)
	// CLR single-chunk wire format: 1-byte length (< 0xFE) followed by payload bytes.
	wire := append([]byte{byte(len(payload))}, payload...)

	// Capped JSON LOB stops storing at maxReadBytes.
	capped := &Lob{
		connection:   &Connection{session: network.NewSessionWithInputBufferForDebug(wire)},
		maxReadBytes: 8,
	}
	if err := capped.readData(); err != nil {
		t.Fatalf("capped readData: %v", err)
	}
	if got := len(capped.data.Bytes()); got != 8 {
		t.Fatalf("capped lob len = %d, want 8", got)
	}

	// Uncapped (non-JSON) LOB reads all bytes unchanged.
	uncapped := &Lob{
		connection:   &Connection{session: network.NewSessionWithInputBufferForDebug(wire)},
		maxReadBytes: 0,
	}
	if err := uncapped.readData(); err != nil {
		t.Fatalf("uncapped readData: %v", err)
	}
	if got := len(uncapped.data.Bytes()); got != len(payload) {
		t.Fatalf("uncapped lob len = %d, want %d", got, len(payload))
	}
}

func TestGetClrLimitedMultiChunkDrainAndAlloc(t *testing.T) {
	// Build a ~4 MiB multi-chunk CLR (0xFE, 16384 chunks of 255 bytes, 0x00 terminator)
	// followed by a trailing sentinel byte 0x7A to prove full stream draining.
	const (
		numChunks = 16384
		chunkLen  = 255
		sentinel  = byte(0x7A)
	)
	var wireBuf bytes.Buffer
	wireBuf.Grow(1 + numChunks*(1+chunkLen) + 2)
	wireBuf.WriteByte(0xFE)
	chunk := bytes.Repeat([]byte("a"), chunkLen)
	for i := 0; i < numChunks; i++ {
		wireBuf.WriteByte(chunkLen)
		wireBuf.Write(chunk)
	}
	wireBuf.WriteByte(0x00)
	wireBuf.WriteByte(sentinel)
	wire := wireBuf.Bytes()

	// 1) Capped read (64 bytes out of ~4 MiB) must not accumulate discarded chunks.
	sess := network.NewSessionWithInputBufferForDebug(wire)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := sess.GetClrLimited(64)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("GetClrLimited(64) err = %v", err)
	}
	if len(got) != 64 || !bytes.Equal(got, bytes.Repeat([]byte("a"), 64)) {
		t.Fatalf("GetClrLimited(64) got len=%d", len(got))
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 256*1024 {
		t.Fatalf("GetClrLimited(64) allocated %d bytes for 4 MiB wire stream, want < 256 KiB", delta)
	}
	nextByte, err := sess.GetByte()
	if err != nil || nextByte != sentinel {
		t.Fatalf("post-drain sentinel = 0x%02X err=%v, want 0x%02X", nextByte, err, sentinel)
	}

	// 2) Zero-budget drain (used when Lob.data already reached maxReadBytes) drains cleanly with 0 retained bytes.
	sess0 := network.NewSessionWithInputBufferForDebug(wire)
	got0, err := sess0.GetClrLimited(0)
	if err != nil {
		t.Fatalf("GetClrLimited(0) err = %v", err)
	}
	if len(got0) != 0 {
		t.Fatalf("GetClrLimited(0) got len=%d, want 0", len(got0))
	}
	nextByte, err = sess0.GetByte()
	if err != nil || nextByte != sentinel {
		t.Fatalf("post-zero-drain sentinel = 0x%02X err=%v, want 0x%02X", nextByte, err, sentinel)
	}
}
