package go_ora

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sijms/go-ora/v2/configurations"
	"github.com/sijms/go-ora/v2/converters"
	"github.com/sijms/go-ora/v2/network"
	"github.com/sijms/go-ora/v2/trace"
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

func TestMaxJsonBytesRejectsInvalidConfigAndBadConnPropagation(t *testing.T) {
	for _, bad := range []string{"-1", "abc", "9999999999999999999999"} {
		if _, err := configurations.ParseConfig("oracle://u:p@localhost:1521/FREEPDB1?MAX+JSON+BYTES=" + bad); err == nil {
			t.Fatalf("MAX JSON BYTES=%q should fail ParseConfig", bad)
		}
	}
	zeroCfg, err := configurations.ParseConfig("oracle://u:p@localhost:1521/FREEPDB1?MAX+JSON+BYTES=0")
	if err != nil || zeroCfg.MaxJsonBytes != 0 {
		t.Fatalf("MAX JSON BYTES=0 got cfg=%+v err=%v", zeroCfg, err)
	}

	wrappedBad := fmt.Errorf("desync: %w", driver.ErrBadConn)
	if !isBadConn(wrappedBad) {
		t.Fatal("isBadConn must recognize wrapped driver.ErrBadConn")
	}

	// A truncated CLR mid-LOB read must surface driver.ErrBadConn and automatically
	// mark the connection bad inside Lob.getDataWithOffsetSize (without manual setBad).
	conn, closeServer := newPipeConnectionForTest(t, nil, func(server net.Conn) {
		defer func() { _ = server.Close() }()
		buf := make([]byte, 4096)
		_, _ = server.Read(buf)
		// TTC msg 14 (LOB data) + chunked CLR declaring 0x7fffffff bytes with only 1 byte.
		payload := []byte{14, 0xFE, 0x04, 0x7F, 0xFF, 0xFF, 0xFF, 'a'}
		_, _ = server.Write(buildTNSDataPacket(payload))
	})
	defer closeServer()
	conn.session.UseBigClrChunks = true
	lob := &Lob{connection: conn, maxReadBytes: 64}
	_, err = lob.getDataWithOffsetSize(context.Background(), 0, 64)
	if !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("lob.getDataWithOffsetSize truncated huge chunk err=%v, want driver.ErrBadConn", err)
	}
	if resetErr := conn.ResetSession(context.Background()); !errors.Is(resetErr, driver.ErrBadConn) {
		t.Fatalf("ResetSession after bad LOB read = %v, want driver.ErrBadConn", resetErr)
	}
}

func buildTNSDataPacket(payload []byte) []byte {
	pktLen := uint32(10 + len(payload))
	pkt := make([]byte, pktLen)
	binary.BigEndian.PutUint32(pkt[0:4], pktLen)
	pkt[4] = byte(network.DATA)
	copy(pkt[10:], payload)
	return pkt
}

func newPipeConnectionForTest(t *testing.T, cfg *configurations.ConnectionConfig, serve func(net.Conn)) (*Connection, func()) {
	t.Helper()
	if cfg == nil {
		cfg = &configurations.ConnectionConfig{
			SessionInfo: configurations.SessionInfo{
				SessionDataUnitSize:   0xFFFF,
				TransportDataUnitSize: 0xFFFF,
			},
			PrefetchRows: 25,
			Lob:          configurations.INLINE,
		}
	}
	server, client := net.Pipe()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		serve(server)
	}()

	sess := network.NewSessionWithConnForDebug(client, cfg)
	strConv := converters.NewStringConverter(871)
	sess.StrConv = strConv
	conn := &Connection{
		State:      Opened,
		tracer:     trace.NilTracer(),
		connOption: cfg,
		session:    sess,
		tcpNego: &TCPNego{
			ServerCharset:  871,
			ServernCharset: 871,
		},
		sStrConv: strConv,
		nStrConv: strConv,
	}
	cleanup := func() {
		_ = client.Close()
		_ = server.Close()
		wg.Wait()
	}
	return conn, cleanup
}

type fakePipeConnector struct {
	t        *testing.T
	connects int32
	mu       sync.Mutex
	conns    []*Connection
	cleanups []func()
	handler  func(connNum int, server net.Conn)
}

func (c *fakePipeConnector) Connect(_ context.Context) (driver.Conn, error) {
	num := int(atomic.AddInt32(&c.connects, 1))
	conn, cleanup := newPipeConnectionForTest(c.t, nil, func(server net.Conn) {
		c.handler(num, server)
	})
	c.mu.Lock()
	c.conns = append(c.conns, conn)
	c.cleanups = append(c.cleanups, cleanup)
	c.mu.Unlock()
	return conn, nil
}

func (c *fakePipeConnector) Driver() driver.Driver { return NewDriver() }

func (c *fakePipeConnector) cleanupAll() {
	c.mu.Lock()
	cleanups := append([]func(){}, c.cleanups...)
	c.mu.Unlock()
	for _, fn := range cleanups {
		fn()
	}
}

func TestProductionQueryAndRowsBadConnMarkingAndSQLPoolReplacement(t *testing.T) {
	ctx := context.Background()

	// 1) Production Connection.QueryContext receiving malformed compressed int width (> 8)
	// must return driver.ErrBadConn and automatically mark the connection bad.
	t.Run("querycontext-malformed-int-marks-bad", func(t *testing.T) {
		conn, cleanup := newPipeConnectionForTest(t, nil, func(server net.Conn) {
			defer func() { _ = server.Close() }()
			buf := make([]byte, 4096)
			_, _ = server.Read(buf)
			// TTC msg 16 (describe): 0-byte prefix, then compressed int width 0x09 (> 8) for maxRowSize.
			_, _ = server.Write(buildTNSDataPacket([]byte{16, 0, 0x09, 1, 2, 3}))
		})
		defer cleanup()

		_, err := conn.QueryContext(ctx, "SELECT 1 FROM DUAL", nil)
		if !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("QueryContext err=%v, want driver.ErrBadConn", err)
		}
		if resetErr := conn.ResetSession(ctx); !errors.Is(resetErr, driver.ErrBadConn) {
			t.Fatalf("ResetSession after malformed QueryContext = %v, want driver.ErrBadConn", resetErr)
		}
	})

	// 2) Production Connection.QueryContext receiving an unknown TTC message code
	// must return driver.ErrBadConn and mark the connection bad.
	t.Run("querycontext-unknown-ttc-code-marks-bad", func(t *testing.T) {
		conn, cleanup := newPipeConnectionForTest(t, nil, func(server net.Conn) {
			defer func() { _ = server.Close() }()
			buf := make([]byte, 4096)
			_, _ = server.Read(buf)
			_, _ = server.Write(buildTNSDataPacket([]byte{0xEE}))
		})
		defer cleanup()

		_, err := conn.QueryContext(ctx, "SELECT 1 FROM DUAL", nil)
		if !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("QueryContext unknown TTC err=%v, want driver.ErrBadConn", err)
		}
		if resetErr := conn.ResetSession(ctx); !errors.Is(resetErr, driver.ErrBadConn) {
			t.Fatalf("ResetSession after unknown TTC code = %v, want driver.ErrBadConn", resetErr)
		}
	})

	// 3) Full database/sql pool test: conn #1 receives a malformed compressed int during QueryContext,
	// marks itself bad, returns driver.ErrBadConn, and database/sql discards it and transparently
	// replaces it with conn #2 which succeeds.
	t.Run("database-sql-discards-and-replaces-bad-conn", func(t *testing.T) {
		connector := &fakePipeConnector{
			t: t,
			handler: func(connNum int, server net.Conn) {
				defer func() { _ = server.Close() }()
				buf := make([]byte, 4096)
				if _, err := server.Read(buf); err != nil {
					return
				}
				if connNum == 1 {
					// Malformed compressed int width (0x09 > 8) inside TTC describe message.
					_, _ = server.Write(buildTNSDataPacket([]byte{16, 0, 0x09, 1, 2, 3}))
					return
				}
				// Valid minimal TTC EndOfCall (msg 9) for healthy replacement conn (Query + Logoff).
				for {
					if _, err := server.Write(buildTNSDataPacket([]byte{9})); err != nil {
						return
					}
					if _, err := server.Read(buf); err != nil {
						return
					}
				}
			},
		}
		defer connector.cleanupAll()

		db := sql.OpenDB(connector)
		defer func() { _ = db.Close() }()
		db.SetMaxOpenConns(1)

		rows, err := db.QueryContext(ctx, "SELECT 1 FROM DUAL")
		if err != nil {
			t.Fatalf("db.QueryContext expected recovery on replacement conn, got err=%v", err)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("rows.Close err=%v", err)
		}

		if got := atomic.LoadInt32(&connector.connects); got != 2 {
			t.Fatalf("connector.connects = %d, want 2 (conn1 discarded, conn2 opened)", got)
		}
		connector.mu.Lock()
		conn1, conn2 := connector.conns[0], connector.conns[1]
		connector.mu.Unlock()
		if resetErr := conn1.ResetSession(ctx); !errors.Is(resetErr, driver.ErrBadConn) {
			t.Fatalf("conn1.ResetSession = %v, want driver.ErrBadConn", resetErr)
		}
		if resetErr := conn2.ResetSession(ctx); resetErr != nil {
			t.Fatalf("conn2.ResetSession = %v, want nil", resetErr)
		}
	})

	// 4) Production Rows.Next -> stmt.fetch -> ParameterInfo.decodeColumnValue hitting
	// malformed compressed int width (> 8) at LOB size decode must return driver.ErrBadConn
	// and mark the connection bad.
	t.Run("rows-next-decodeColumnValue-malformed-int-marks-bad", func(t *testing.T) {
		conn, cleanup := newPipeConnectionForTest(t, nil, func(server net.Conn) {
			defer func() { _ = server.Close() }()
			buf := make([]byte, 4096)
			_, _ = server.Read(buf)
			// TTC msg 7 (row): INLINE OCIBlobLocator maxSize=1 (0x01,0x01), then malformed
			// compressed int width 0x09 (> 8) when decoding 8-byte LOB size.
			_, _ = server.Write(buildTNSDataPacket([]byte{7, 0x01, 0x01, 0x09, 1, 2, 3}))
		})
		defer cleanup()

		stmt := NewStmt("SELECT j FROM t", conn)
		stmt._hasMoreRows = true
		stmt._hasBLOB = true
		stmt.columns = []ParameterInfo{
			{Name: "J", DataType: OCIBlobLocator, IsJson: true, getDataFromServer: true},
		}
		ds := &DataSet{}
		rs := ds.currentResultSet()
		rs.parent = stmt
		rs.cols = &stmt.columns
		rs.columnCount = 1

		dest := make([]driver.Value, 1)
		err := ds.Next(dest)
		if !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("DataSet.Next malformed LOB size err=%v, want driver.ErrBadConn", err)
		}
		if resetErr := conn.ResetSession(ctx); !errors.Is(resetErr, driver.ErrBadConn) {
			t.Fatalf("ResetSession after malformed decodeColumnValue = %v, want driver.ErrBadConn", resetErr)
		}
	})

	// 5) Production Rows.Next -> stmt.fetch -> ParameterInfo.decodeColumnValue receiving a
	// multi-packet oversized JSON LOB locator (2 MiB across 64 TNS DATA packets > 64 KiB cap)
	// must fail immediately with driver.ErrBadConn, stay memory-bounded, and mark the connection bad.
	t.Run("rows-next-decodeColumnValue-multipacket-oversized-locator", func(t *testing.T) {
		cfg := &configurations.ConnectionConfig{
			SessionInfo: configurations.SessionInfo{
				SessionDataUnitSize:   0xFFFF,
				TransportDataUnitSize: 0xFFFF,
			},
			PrefetchRows: 25,
			Lob:          configurations.INLINE,
			MaxJsonBytes: 1024,
		}
		const (
			numPackets = 64
			chunkLen   = 32 * 1024
		)
		chunkPayload := bytes.Repeat([]byte("L"), chunkLen)
		helper := network.NewSessionWithInputBufferForDebug(nil)
		var lenPrefix bytes.Buffer
		helper.WriteUint(&lenPrefix, uint32(chunkLen), 4, true, true)

		// Pre-build packets so server writes do not add allocations during MemStats window.
		var p1Body, midBody bytes.Buffer
		p1Body.Write([]byte{7, 0x01, 0x01, 0x01, 0x64, 0x01, 0x64, 0x02, '{', '}', 0xFE})
		p1Body.Write(lenPrefix.Bytes())
		p1Body.Write(chunkPayload)
		midBody.Write(lenPrefix.Bytes())
		midBody.Write(chunkPayload)
		p1 := buildTNSDataPacket(p1Body.Bytes())
		midPkt := buildTNSDataPacket(midBody.Bytes())

		var packetsSent int32
		conn, cleanup := newPipeConnectionForTest(t, cfg, func(server net.Conn) {
			defer func() { _ = server.Close() }()
			buf := make([]byte, 4096)
			if _, err := server.Read(buf); err != nil {
				return
			}
			for i := 0; i < numPackets; i++ {
				pkt := midPkt
				if i == 0 {
					pkt = p1
				}
				if _, err := server.Write(pkt); err != nil {
					return
				}
				atomic.AddInt32(&packetsSent, 1)
			}
		})
		defer cleanup()
		conn.session.UseBigClrChunks = true

		stmt := NewStmt("SELECT j FROM t", conn)
		stmt._hasMoreRows = true
		stmt._hasBLOB = true
		stmt.columns = []ParameterInfo{
			{Name: "J", DataType: OCIBlobLocator, IsJson: true, getDataFromServer: true},
		}
		ds := &DataSet{}
		rs := ds.currentResultSet()
		rs.parent = stmt
		rs.cols = &stmt.columns
		rs.columnCount = 1

		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		dest := make([]driver.Value, 1)
		err := ds.Next(dest)
		runtime.ReadMemStats(&after)
		cleanup()

		if !errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("DataSet.Next oversized locator err=%v, want driver.ErrBadConn", err)
		}
		if resetErr := conn.ResetSession(ctx); !errors.Is(resetErr, driver.ErrBadConn) {
			t.Fatalf("ResetSession after oversized locator = %v, want driver.ErrBadConn", resetErr)
		}
		if got := atomic.LoadInt32(&packetsSent); got >= 10 {
			t.Fatalf("oversized locator consumed %d of %d packets, want fail-fast after 64 KiB", got, numPackets)
		}
		if delta := after.TotalAlloc - before.TotalAlloc; delta > 1024*1024 {
			t.Fatalf("oversized locator allocated %d bytes for 2 MiB stream, want < 1 MiB", delta)
		}
	})
}
