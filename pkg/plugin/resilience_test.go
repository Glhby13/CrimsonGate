package plugin

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

type fakeTimeoutErr struct{ msg string }

func (e fakeTimeoutErr) Error() string   { return e.msg }
func (e fakeTimeoutErr) Timeout() bool   { return true }
func (e fakeTimeoutErr) Temporary() bool { return true }

func TestSafeErrorMappingAndSanitization(t *testing.T) {
	sensitiveTokens := []string{
		"oracle://",
		"Sup3rS3cret!",
		"GRAFANA_RO",
		"10.20.30.40",
		"db.internal.corp",
		"1521",
		"FREEPDB1",
		"SENSITIVE_TABLE",
	}

	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "nil error",
			err:  nil,
			want: "",
		},
		{
			name: "ORA-01017 invalid credentials",
			err:  errors.New("ORA-01017: invalid username/password; logon denied for oracle://GRAFANA_RO:Sup3rS3cret!@10.20.30.40:1521/FREEPDB1"),
			want: "authentication failed (ORA-01017): check user/password",
		},
		{
			name: "ORA-28000 account locked",
			err:  errors.New("ORA-28000: the account is locked (user=GRAFANA_RO host=10.20.30.40)"),
			want: "account is locked (ORA-28000): contact your DBA to unlock the account",
		},
		{
			name: "ORA-28001 password expired",
			err:  errors.New("ORA-28001: the password has expired for GRAFANA_RO at 10.20.30.40:1521"),
			want: "password has expired (ORA-28001): update the database user password",
		},
		{
			name: "ORA-28002 password expiring soon",
			err:  errors.New("ORA-28002: the password will expire within 7 days"),
			want: "password will expire soon (ORA-28002): update the database user password",
		},
		{
			name: "ORA-01013 query canceled",
			err:  errors.New("ORA-01013: user requested cancel of current operation on SENSITIVE_TABLE"),
			want: "query canceled or timed out (ORA-01013)",
		},
		{
			name: "ORA-12514 unknown service",
			err:  errors.New("ORA-12514: TNS:listener does not currently know of service FREEPDB1"),
			want: "unknown service (ORA-12514): check serviceName or descriptor",
		},
		{
			name: "ORA-12541 no listener",
			err:  errors.New("ORA-12541: TNS:no listener at 10.20.30.40:1521"),
			want: "no listener (ORA-12541): check host and port",
		},
		{
			name: "ORA-12545 host unreachable",
			err:  errors.New("ORA-12545: Connect failed because target host db.internal.corp does not exist"),
			want: "cannot reach database host (ORA-12545): check host and network",
		},
		{
			name: "ORA-12154 connect descriptor",
			err:  errors.New("ORA-12154: TNS:could not resolve the connect identifier FREEPDB1"),
			want: "cannot resolve connect descriptor (ORA-12154)",
		},
		{
			name: "ORA-12170 connection timeout",
			err:  errors.New("ORA-12170: TNS:Connect timeout occurred to 10.20.30.40:1521"),
			want: "connection timeout (ORA-12170): check host, port, and firewall",
		},
		{
			name: "ORA-01033 startup or shutdown",
			err:  errors.New("ORA-01033: ORACLE initialization or shutdown in progress"),
			want: "database is starting up or shutting down (ORA-01033): retry shortly",
		},
		{
			name: "ORA-01034 oracle not available",
			err:  errors.New("ORA-01034: ORACLE not available"),
			want: "Oracle database unavailable (ORA-01034): instance is not running",
		},
		{
			name: "ORA-01089 immediate shutdown",
			err:  errors.New("ORA-01089: immediate shutdown or close in progress"),
			want: "database is shutting down (ORA-01089): retry shortly",
		},
		{
			name: "ORA-03113 end-of-file on communication channel",
			err:  errors.New("ORA-03113: end-of-file on communication channel"),
			want: "database connection lost (ORA-03113): retry the query",
		},
		{
			name: "ORA-03114 not connected",
			err:  errors.New("ORA-03114: not connected to ORACLE"),
			want: "not connected to Oracle (ORA-03114): retry the query",
		},
		{
			name: "ORA-03135 connection lost contact",
			err:  errors.New("ORA-03135: connection lost contact"),
			want: "database connection lost (ORA-03135): retry the query",
		},
		{
			name: "ORA-00028 session killed",
			err:  errors.New("ORA-00028: your session has been killed"),
			want: "database session terminated (ORA-00028): retry the query",
		},
		{
			name: "ORA-28860 fatal SSL error",
			err:  errors.New("ORA-28860: Fatal SSL error on db.internal.corp"),
			want: "TLS connection failed (ORA-28860): check CA, certificate, hostname and wallet",
		},
		{
			name: "ORA-29024 cert validation failure",
			err:  errors.New("ORA-29024: Certificate validation failure"),
			want: "TLS certificate validation failed (ORA-29024): check CA, certificate, hostname and wallet",
		},
		{
			name: "unmapped ORA code strips details",
			err:  errors.New(`ORA-01555: snapshot too old: rollback segment "SENSITIVE_UNDO" too small`),
			want: "Oracle error ORA-01555",
		},
		{
			name: "SQL authoring error uses static text without echoing identifiers",
			err:  errors.New(`ORA-00942: table or view "SENSITIVE_TABLE" does not exist`),
			want: "table or view does not exist, or the user has no access (ORA-00942)",
		},
		{
			name: "TNSType 119 native JSON",
			err:  errors.New("unable to decode oracle type TNSType(119)"),
			want: "native Oracle JSON requires JSON_SERIALIZE(column RETURNING CLOB) with go-ora v2",
		},
		{
			name: "x509 TLS failure",
			err:  errors.New("x509: certificate is valid for db.internal.corp, not 10.20.30.40"),
			want: "TLS connection failed: check CA, certificate, hostname and wallet",
		},
		{
			name: "context deadline exceeded",
			err:  fmt.Errorf("dial 10.20.30.40:1521: %w", context.DeadlineExceeded),
			want: "query timeout exceeded (deadline exceeded)",
		},
		{
			name: "net.Error i/o timeout",
			err:  fakeTimeoutErr{msg: "read tcp 127.0.0.1:54321->10.20.30.40:1521: i/o timeout"},
			want: "query timeout exceeded (deadline exceeded)",
		},
		{
			name: "context canceled",
			err:  fmt.Errorf("query on SENSITIVE_TABLE: %w", context.Canceled),
			want: "query canceled",
		},
		{
			name: "connection refused",
			err:  fmt.Errorf("dial tcp 10.20.30.40:1521: connect: %w", syscall.ECONNREFUSED),
			want: "cannot connect to Oracle listener: connection refused; check host and port",
		},
		{
			name: "DNS lookup failure",
			err:  errors.New("dial tcp: lookup db.internal.corp: no such host"),
			want: "cannot resolve database host; check host setting",
		},
		{
			name: "driver.ErrBadConn",
			err:  fmt.Errorf("session 10.20.30.40:1521: %w", driver.ErrBadConn),
			want: "database connection lost; retry the query",
		},
		{
			name: "connection reset by peer",
			err:  fmt.Errorf("read tcp 10.20.30.40:1521: %w", syscall.ECONNRESET),
			want: "database connection lost; retry the query",
		},
		{
			name: "unexpected EOF",
			err:  io.ErrUnexpectedEOF,
			want: "database connection lost; retry the query",
		},
		{
			name: "generic error with full DSN never leaks",
			err:  errors.New("failed connecting oracle://GRAFANA_RO:Sup3rS3cret!@10.20.30.40:1521/FREEPDB1 on SENSITIVE_TABLE"),
			want: "Oracle operation failed; check connectivity and datasource settings",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := safeError(tc.err)
			if got != tc.want {
				t.Fatalf("safeError() = %q, want %q", got, tc.want)
			}
			for _, tok := range sensitiveTokens {
				if strings.Contains(got, tok) {
					t.Fatalf("safeError() leaked sensitive token %q in %q", tok, got)
				}
			}
		})
	}

	// Deterministic ordering when multiple ORA codes appear in one error string.
	multi := errors.New("ORA-28000 wrapped by ORA-01017")
	for i := 0; i < 50; i++ {
		if got := safeError(multi); got != "account is locked (ORA-28000): contact your DBA to unlock the account" {
			t.Fatalf("non-deterministic mapping on iteration %d: %q", i, got)
		}
	}
}

func TestCheckHealthSkipsFallbackOnTerminalErrors(t *testing.T) {
	terminalCases := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{"wrong password", errors.New("ORA-01017: invalid username/password"), "authentication failed (ORA-01017): check user/password"},
		{"locked account", errors.New("ORA-28000: account is locked"), "account is locked (ORA-28000): contact your DBA to unlock the account"},
		{"expired password", errors.New("ORA-28001: password expired"), "password has expired (ORA-28001): update the database user password"},
		{"connection refused", syscall.ECONNREFUSED, "cannot connect to Oracle listener: connection refused; check host and port"},
		{"deadline exceeded", context.DeadlineExceeded, "query timeout exceeded (deadline exceeded)"},
	}

	for _, tc := range terminalCases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()

			// Only v$version should be attempted; PRODUCT_COMPONENT_VERSION must NOT be queried.
			mock.ExpectQuery("SELECT banner FROM v\\$version").WillReturnError(tc.err)

			d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2}}
			res, hErr := d.CheckHealth(context.Background(), &backend.CheckHealthRequest{})
			if hErr != nil {
				t.Fatalf("unexpected error: %v", hErr)
			}
			if res.Status != backend.HealthStatusError || res.Message != tc.wantMsg {
				t.Fatalf("CheckHealth = (%v, %q), want (Error, %q)", res.Status, res.Message, tc.wantMsg)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}

	// Verify ORA-01031 (insufficient privileges) still falls back to PRODUCT_COMPONENT_VERSION.
	t.Run("ORA-01031 falls back", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		mock.ExpectQuery("SELECT banner FROM v\\$version").WillReturnError(errors.New("ORA-01031: insufficient privileges"))
		mock.ExpectQuery("SELECT \\* FROM PRODUCT_COMPONENT_VERSION").WillReturnRows(
			sqlmock.NewRows([]string{"PRODUCT", "VERSION"}).AddRow("Oracle Database 23ai Free", "23.26.4.0.0"),
		)
		d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2}}
		res, hErr := d.CheckHealth(context.Background(), &backend.CheckHealthRequest{})
		if hErr != nil || res.Status != backend.HealthStatusOk || res.Message != "Connected. Oracle 23.26.4.0.0" {
			t.Fatalf("unexpected CheckHealth result: %+v err=%v", res, hErr)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConfigurePoolSettings(t *testing.T) {
	db, _, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	// Verify MaxOpenConns and sensible defaults when ConnMaxLifetimeSeconds is unset.
	configurePool(db, &models.PluginSettings{MaxOpenConns: 7, MaxIdleConns: 3, ConnMaxLifetimeSeconds: 0})
	if got := db.Stats().MaxOpenConnections; got != 7 {
		t.Fatalf("MaxOpenConnections = %d, want 7", got)
	}

	// Verify short ConnMaxLifetime caps ConnMaxIdleTime cleanly without panic.
	configurePool(db, &models.PluginSettings{MaxOpenConns: 4, MaxIdleConns: 2, ConnMaxLifetimeSeconds: 30})
	if got := db.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("MaxOpenConnections = %d, want 4", got)
	}
}

// --- Fake driver/connector helpers for resilientConn unit tests ---

type stubRows struct {
	returned bool
	val      int64
}

func (r *stubRows) Columns() []string { return []string{"OK"} }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.returned {
		return io.EOF
	}
	r.returned = true
	dest[0] = r.val
	return nil
}

type stubConn struct {
	id       int64
	queryFn  func(ctx context.Context, query string) (driver.Rows, error)
	execFn   func(ctx context.Context, query string) (driver.Result, error)
	pingFn   func(ctx context.Context) error
	closeFn  func() error
	closed   atomic.Bool
	resetErr error
}

func (c *stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stubConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *stubConn) Close() error {
	c.closed.Store(true)
	if c.closeFn != nil {
		return c.closeFn()
	}
	return nil
}
func (c *stubConn) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.queryFn != nil {
		return c.queryFn(ctx, query)
	}
	return &stubRows{val: c.id}, nil
}
func (c *stubConn) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if c.execFn != nil {
		return c.execFn(ctx, query)
	}
	return driver.RowsAffected(1), nil
}
func (c *stubConn) ResetSession(context.Context) error { return c.resetErr }

// pingableStubConn adds driver.Pinger to stubConn to mirror go-ora's Connection.
type pingableStubConn struct {
	*stubConn
}

func (c *pingableStubConn) Ping(ctx context.Context) error {
	if c.pingFn != nil {
		return c.pingFn(ctx)
	}
	return nil
}

type stubConnector struct {
	mu      sync.Mutex
	connect func(attempt int64) (driver.Conn, error)
	count   atomic.Int64
}

func (c *stubConnector) Connect(context.Context) (driver.Conn, error) {
	n := c.count.Add(1)
	c.mu.Lock()
	fn := c.connect
	c.mu.Unlock()
	return fn(n)
}
func (c *stubConnector) Driver() driver.Driver { return nil }

// TestResilientConnDiscardsBrokenIdleAtCheckoutAndRecovers verifies that dead
// idle connections are detected pre-send during ResetSession (via Ping or
// inner ResetSession) and transparently replaced without replaying SQL.
func TestResilientConnDiscardsBrokenIdleAtCheckoutAndRecovers(t *testing.T) {
	brokenErrors := []struct {
		name string
		err  error
	}{
		{"ECONNRESET on ping", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}},
		{"io.EOF on ping", io.EOF},
		{"syscall.EPIPE on ping", syscall.EPIPE},
		{"ORA-03113 on ping", errors.New("ORA-03113: end-of-file on communication channel")},
		{"ORA-03114 on ping", errors.New("ORA-03114: not connected to ORACLE")},
		{"ORA-03135 on ping", errors.New("ORA-03135: connection lost contact")},
	}

	for _, tc := range brokenErrors {
		t.Run(tc.name, func(t *testing.T) {
			var firstConn *stubConn
			var failIdle atomic.Bool
			var queryCallsOnFirst atomic.Int64
			nowMu := sync.Mutex{}
			fakeNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
			nowFn := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return fakeNow
			}
			advanceClock := func(d time.Duration) {
				nowMu.Lock()
				fakeNow = fakeNow.Add(d)
				nowMu.Unlock()
			}

			sc := &stubConnector{
				connect: func(attempt int64) (driver.Conn, error) {
					conn := &stubConn{id: attempt}
					if attempt == 1 {
						firstConn = conn
						conn.pingFn = func(context.Context) error {
							if failIdle.Load() {
								return tc.err
							}
							return nil
						}
						conn.queryFn = func(_ context.Context, _ string) (driver.Rows, error) {
							queryCallsOnFirst.Add(1)
							return &stubRows{val: attempt}, nil
						}
					}
					return newResilientConnWithOptions(&pingableStubConn{stubConn: conn}, nil, 50*time.Millisecond, defaultPingIdleThreshold, nowFn), nil
				},
			}

			db := sql.OpenDB(sc)
			defer func() { _ = db.Close() }()
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(1)

			// 1. Warm idle pool with connection #1.
			var v int64
			if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
				t.Fatalf("warmup query failed: v=%d err=%v", v, err)
			}

			// 2. Simulate connection sitting idle past pingIdleThreshold and DB stop/restart.
			advanceClock(defaultPingIdleThreshold + time.Second)
			failIdle.Store(true)

			// 3. Next query detects dead idle conn in ResetSession before sending SQL,
			//    discards conn #1, and executes on fresh conn #2.
			if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
				t.Fatalf("recovery query failed: v=%d err=%v (connects=%d)", v, err, sc.count.Load())
			}
			if !firstConn.closed.Load() {
				t.Fatal("broken idle connection was not closed/discarded")
			}
			if got := queryCallsOnFirst.Load(); got != 1 {
				t.Fatalf("broken idle conn received %d query calls, want 1 (only warmup)", got)
			}
		})
	}
}

// TestResilientConnDoesNotReplayAfterSend verifies Finding 1: post-send
// connection failures (after bytes were written, or when write state cannot be
// proven pre-send) are NEVER mapped to driver.ErrBadConn so database/sql never
// replays DML/PLSQL. The broken connection is marked bad and discarded so the
// next query succeeds on a fresh connection.
func TestResilientConnDoesNotReplayAfterSend(t *testing.T) {
	postSendErrs := []struct {
		name    string
		err     error
		wantSub string
	}{
		{"io.EOF", io.EOF, "database connection lost"},
		{"ECONNRESET", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, "database connection lost"},
		{"ORA-03113", errors.New("ORA-03113: end-of-file on communication channel"), "ORA-03113"},
		{"driver.ErrBadConn", driver.ErrBadConn, "database connection lost"},
	}

	for _, tracked := range []bool{true, false} {
		mode := "untracked_conn"
		if tracked {
			mode = "tracked_bytes_written"
		}
		for _, op := range []string{"Exec", "Query"} {
			for _, tc := range postSendErrs {
				t.Run(fmt.Sprintf("%s/%s/%s", mode, op, tc.name), func(t *testing.T) {
					var firstConn *stubConn
					var executed atomic.Int64

					sc := &stubConnector{
						connect: func(attempt int64) (driver.Conn, error) {
							conn := &stubConn{id: attempt}
							var netFn func() net.Conn
							var tcNet *trackedConn
							if attempt == 1 {
								firstConn = conn
								if tracked {
									client, server := net.Pipe()
									t.Cleanup(func() {
										_ = client.Close()
										_ = server.Close()
									})
									go func() {
										buf := make([]byte, 64)
										_, _ = server.Read(buf)
									}()
									tcNet = &trackedConn{Conn: client}
									netFn = func() net.Conn { return tcNet }
								}
								conn.execFn = func(_ context.Context, _ string) (driver.Result, error) {
									executed.Add(1)
									if tcNet != nil {
										if _, err := tcNet.Write([]byte("BEGIN commit_tx; END;")); err != nil {
											return nil, err
										}
									}
									return nil, tc.err
								}
								conn.queryFn = func(_ context.Context, _ string) (driver.Rows, error) {
									executed.Add(1)
									if tcNet != nil {
										if _, err := tcNet.Write([]byte("SELECT side_effect() FROM dual")); err != nil {
											return nil, err
										}
									}
									return nil, tc.err
								}
							}
							return newResilientConn(conn, netFn, 50*time.Millisecond), nil
						},
					}

					db := sql.OpenDB(sc)
					defer func() { _ = db.Close() }()
					db.SetMaxOpenConns(1)
					db.SetMaxIdleConns(1)

					// 1. Failing-after-send operation MUST execute exactly once and return non-retryable sanitized error.
					var opErr error
					if op == "Exec" {
						_, opErr = db.ExecContext(context.Background(), "BEGIN commit_tx; END;")
					} else {
						var v int64
						opErr = db.QueryRowContext(context.Background(), "SELECT side_effect() FROM dual").Scan(&v)
					}
					if opErr == nil {
						t.Fatalf("expected post-send %s to fail, got nil", op)
					}
					if errors.Is(opErr, driver.ErrBadConn) {
						t.Fatalf("post-send %s must not return driver.ErrBadConn: %v", op, opErr)
					}
					if got := executed.Load(); got != 1 {
						t.Fatalf("post-send %s executed %d times, want exactly 1 (no replay)", op, got)
					}
					if !strings.Contains(opErr.Error(), tc.wantSub) {
						t.Fatalf("sanitized error %q missing expected %q", opErr.Error(), tc.wantSub)
					}
					if got := safeError(opErr); !strings.Contains(got, tc.wantSub) {
						t.Fatalf("safeError(post-send err) = %q, want substring %q", got, tc.wantSub)
					}
					if !firstConn.closed.Load() {
						t.Fatal("broken connection was not discarded on release")
					}

					// 2. Subsequent operation must transparently dial fresh connection #2 and succeed.
					if op == "Exec" {
						if _, err := db.ExecContext(context.Background(), "BEGIN ok_tx; END;"); err != nil {
							t.Fatalf("next Exec on fresh conn failed: %v", err)
						}
					} else {
						var v int64
						if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
							t.Fatalf("next Query on fresh conn failed: v=%d err=%v", v, err)
						}
					}
					if got := sc.count.Load(); got != 2 {
						t.Fatalf("expected 2 total connections dialed, got %d", got)
					}
				})
			}
		}
	}
}

// TestResilientConnRetriesProvenPreSendError verifies that when trackedConn
// proves zero bytes were written for the statement, broken-conn errors still
// return driver.ErrBadConn so database/sql retries cleanly on a fresh conn.
func TestResilientConnRetriesProvenPreSendError(t *testing.T) {
	var firstConn *stubConn
	var attempt1Calls atomic.Int64

	sc := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			conn := &stubConn{id: attempt}
			if attempt == 1 {
				firstConn = conn
				client, server := net.Pipe()
				t.Cleanup(func() {
					_ = client.Close()
					_ = server.Close()
				})
				tcNet := &trackedConn{Conn: client}
				conn.queryFn = func(_ context.Context, _ string) (driver.Rows, error) {
					attempt1Calls.Add(1)
					// Fail before any bytes are written to tcNet.
					return nil, syscall.EPIPE
				}
				return newResilientConn(conn, func() net.Conn { return tcNet }, 50*time.Millisecond), nil
			}
			return newResilientConn(conn, nil, 50*time.Millisecond), nil
		},
	}

	db := sql.OpenDB(sc)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	var v int64
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
		t.Fatalf("proven pre-send retry failed: v=%d err=%v", v, err)
	}
	if !firstConn.closed.Load() {
		t.Fatal("first connection was not closed after pre-send failure")
	}
	if attempt1Calls.Load() != 1 {
		t.Fatalf("attempt1Calls = %d, want 1", attempt1Calls.Load())
	}
}

// blockingFetchRows yields one row, then blocks reading from a paused socket on the second Next.
type blockingFetchRows struct {
	c        net.Conn
	served   int
	closed   atomic.Int64
	metaName string
}

func (r *blockingFetchRows) Columns() []string { return []string{"VAL"} }
func (r *blockingFetchRows) Close() error {
	r.closed.Add(1)
	return nil
}
func (r *blockingFetchRows) Next(dest []driver.Value) error {
	if r.served == 0 {
		r.served++
		dest[0] = int64(42)
		return nil
	}
	buf := make([]byte, 8)
	_, err := r.c.Read(buf)
	return err
}
func (r *blockingFetchRows) ColumnTypeDatabaseTypeName(int) string { return r.metaName }
func (r *blockingFetchRows) ColumnTypeLength(int) (int64, bool)    { return 64, true }
func (r *blockingFetchRows) ColumnTypeNullable(int) (bool, bool)   { return true, true }
func (r *blockingFetchRows) ColumnTypePrecisionScale(int) (int64, int64, bool) {
	return 10, 2, true
}
func (r *blockingFetchRows) ColumnTypeScanType(int) reflect.Type { return reflect.TypeFor[int64]() }
func (r *blockingFetchRows) HasNextResultSet() bool              { return false }
func (r *blockingFetchRows) NextResultSet() error                { return io.EOF }

// TestResilientConnWatchdogActiveDuringRowsNextAndMetadataPreserved verifies
// Finding 2: watchdog stays active across Rows.Next until Rows.Close, unblocks
// a paused socket during row fetching, preserves optional Rows interfaces, and
// leaves no leaked watcher goroutines.
func TestResilientConnWatchdogActiveDuringRowsNextAndMetadataPreserved(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()

	var firstInner *stubConn
	var fetchRows *blockingFetchRows

	sc := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			conn := &stubConn{id: attempt}
			if attempt == 1 {
				firstInner = conn
				fetchRows = &blockingFetchRows{c: client, metaName: "NUMBER"}
				conn.queryFn = func(_ context.Context, _ string) (driver.Rows, error) {
					return fetchRows, nil
				}
				return newResilientConn(conn, func() net.Conn { return client }, 40*time.Millisecond), nil
			}
			return newResilientConn(conn, nil, 40*time.Millisecond), nil
		},
	}

	db := sql.OpenDB(sc)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rows, err := db.QueryContext(ctx, "SELECT val FROM big_table")
	if err != nil {
		t.Fatalf("QueryContext failed: %v", err)
	}

	// Verify optional driver.RowsColumnType* metadata interfaces are preserved.
	colTypes, err := rows.ColumnTypes()
	if err != nil || len(colTypes) != 1 {
		t.Fatalf("ColumnTypes failed: len=%d err=%v", len(colTypes), err)
	}
	if got := colTypes[0].DatabaseTypeName(); got != "NUMBER" {
		t.Fatalf("DatabaseTypeName = %q, want NUMBER", got)
	}
	if l, ok := colTypes[0].Length(); !ok || l != 64 {
		t.Fatalf("Length = (%d, %v), want (64, true)", l, ok)
	}
	if nullable, ok := colTypes[0].Nullable(); !ok || !nullable {
		t.Fatalf("Nullable = (%v, %v), want (true, true)", nullable, ok)
	}
	if p, s, ok := colTypes[0].DecimalSize(); !ok || p != 10 || s != 2 {
		t.Fatalf("DecimalSize = (%d, %d, %v), want (10, 2, true)", p, s, ok)
	}
	if st := colTypes[0].ScanType(); st != reflect.TypeFor[int64]() {
		t.Fatalf("ScanType = %v, want int64", st)
	}

	// First row succeeds immediately.
	if !rows.Next() {
		t.Fatalf("expected first row, err=%v", rows.Err())
	}
	var gotVal int64
	if err := rows.Scan(&gotVal); err != nil || gotVal != 42 {
		t.Fatalf("Scan first row = (%d, %v), want (42, nil)", gotVal, err)
	}

	// Second Next blocks on paused socket; canceling ctx must unblock after grace.
	nextDone := make(chan bool, 1)
	go func() {
		nextDone <- rows.Next()
	}()
	time.Sleep(25 * time.Millisecond)
	cancelStart := time.Now()
	cancel()

	select {
	case more := <-nextDone:
		if more {
			t.Fatal("expected Next to return false after ctx cancel")
		}
	case <-time.After(1 * time.Second):
		_ = client.Close()
		t.Fatal("Rows.Next hung past ctx cancel + grace")
	}
	if elapsed := time.Since(cancelStart); elapsed > 500*time.Millisecond {
		t.Fatalf("Rows.Next took %s after cancel, expected prompt unblock", elapsed)
	}
	if !errors.Is(rows.Err(), context.Canceled) {
		t.Fatalf("rows.Err() = %v, want context.Canceled", rows.Err())
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("rows.Close() failed: %v", err)
	}
	if !firstInner.closed.Load() {
		t.Fatal("timed-out connection was not discarded after Rows.Close")
	}

	// Pool capacity must be released so next query succeeds on fresh conn #2.
	var v int64
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
		t.Fatalf("pool did not recover after canceled fetch: v=%d err=%v", v, err)
	}
}

// singleCloseNetConn panics if Close is invoked more than once, verifying
// double-close safety across grace expiry, trackedConn, and resilientConn.Close.
type singleCloseNetConn struct {
	net.Conn
	closes atomic.Int64
}

func (c *singleCloseNetConn) Close() error {
	if c.closes.Add(1) > 1 {
		panic("double Close on raw net.Conn")
	}
	return c.Conn.Close()
}

// TestResilientConnGraceExpiryClosesSocketDefeatingDeadlineReset verifies
// Finding 3: on grace expiry, the raw socket is closed so a driver that resets
// read deadlines before subsequent reads (like go-ora's session.initRead loop)
// cannot extend the hang, and double-close never panics.
func TestResilientConnGraceExpiryClosesSocketDefeatingDeadlineReset(t *testing.T) {
	rawClient, server := net.Pipe()
	defer func() { _ = server.Close() }()

	strictClient := &singleCloseNetConn{Conn: rawClient}
	tcClient := &trackedConn{Conn: strictClient}

	var readLoops atomic.Int64
	inner := &stubConn{
		id: 1,
		queryFn: func(_ context.Context, _ string) (driver.Rows, error) {
			buf := make([]byte, 16)
			for i := 0; i < 5; i++ {
				readLoops.Add(1)
				// Mimic go-ora network/session.go initRead(): overwrite deadline before each read.
				_ = tcClient.SetReadDeadline(time.Now().Add(30 * time.Second))
				_, err := tcClient.Read(buf)
				if err == nil {
					continue
				}
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					// If watchdog only called SetDeadline without closing, the next iteration
					// resets the deadline to +30s and hangs!
					continue
				}
				return nil, err
			}
			return nil, errors.New("unexpected loop completion")
		},
		closeFn: func() error {
			// Mimic go-ora session.Disconnect() also closing the socket.
			return tcClient.Close()
		},
	}

	sc := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			if attempt == 1 {
				return newResilientConn(inner, func() net.Conn { return tcClient }, 40*time.Millisecond), nil
			}
			return newResilientConn(&stubConn{id: attempt}, nil, 40*time.Millisecond), nil
		},
	}

	db := sql.OpenDB(sc)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	start := time.Now()
	var v int64
	err := db.QueryRowContext(ctx, "SELECT * FROM slow_partial_read").Scan(&v)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 1*time.Second {
		t.Fatalf("driver deadline reset extended hang to %s", elapsed)
	}
	if strictClient.closes.Load() != 1 {
		t.Fatalf("raw net.Conn closed %d times, want 1", strictClient.closes.Load())
	}
	if !inner.closed.Load() {
		t.Fatal("broken connection was not discarded")
	}

	// Next query must succeed on fresh conn #2.
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
		t.Fatalf("recovery query failed: v=%d err=%v", v, err)
	}
}

// TestResilientConnNoGoroutineLeakAndDoubleCloseSafe verifies watchers exit on
// all paths (normal close, error return, double Close on rows and conn).
func TestResilientConnNoGoroutineLeakAndDoubleCloseSafe(t *testing.T) {
	// Warm up runtime goroutines.
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	for i := 0; i < 20; i++ {
		client, server := net.Pipe()
		strict := &singleCloseNetConn{Conn: client}
		rc := newResilientConn(&stubConn{id: int64(i + 1)}, func() net.Conn { return strict }, 25*time.Millisecond)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, err := rc.QueryContext(ctx, "SELECT 1 FROM dual", nil)
		if err != nil {
			cancel()
			_ = server.Close()
			t.Fatalf("iter %d QueryContext failed: %v", i, err)
		}
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			cancel()
			_ = server.Close()
			t.Fatalf("iter %d Next failed: %v", i, err)
		}
		// Double-close rows must be safe and stop watchdog exactly once.
		if err := rows.Close(); err != nil {
			cancel()
			_ = server.Close()
			t.Fatalf("iter %d rows.Close #1 failed: %v", i, err)
		}
		if err := rows.Close(); err != nil {
			cancel()
			_ = server.Close()
			t.Fatalf("iter %d rows.Close #2 failed: %v", i, err)
		}
		// Double-close conn on bad conn must not double-close raw net.Conn.
		rc.bad.Store(true)
		_ = rc.Close()
		_ = rc.Close()
		cancel()
		_ = server.Close()
	}

	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+4 {
		t.Fatalf("potential goroutine leak: before=%d after=%d", baseGoroutines, afterGoroutines)
	}
}

func TestResilientConnUnblocksPausedSocketAndDiscards(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()

	// Never write from server to simulate a paused container / network blackhole.
	var closeStartedWithoutHang atomic.Bool
	inner := &stubConn{
		id: 1,
		queryFn: func(_ context.Context, _ string) (driver.Rows, error) {
			buf := make([]byte, 16)
			_, err := client.Read(buf)
			return nil, err
		},
		closeFn: func() error {
			// Verify resilientConn.Close() already closed the raw socket so a Logoff write fails immediately.
			_, err := client.Write([]byte("logoff"))
			if err != nil {
				closeStartedWithoutHang.Store(true)
			}
			return nil
		},
	}

	var connects atomic.Int64
	sc := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			connects.Store(attempt)
			if attempt == 1 {
				return newResilientConn(inner, func() net.Conn { return client }, 50*time.Millisecond), nil
			}
			return newResilientConn(&stubConn{id: attempt}, nil, 50*time.Millisecond), nil
		},
	}

	db := sql.OpenDB(sc)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	var v int64
	err := db.QueryRowContext(ctx, "SELECT * FROM slow").Scan(&v)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("paused query hung for %s", elapsed)
	}
	if !inner.closed.Load() {
		t.Fatal("timed-out connection was not discarded from pool")
	}
	if !closeStartedWithoutHang.Load() {
		t.Fatal("raw net.Conn was not closed before inner.Close() on bad connection")
	}

	// Next query must dial fresh connection #2 and succeed.
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
		t.Fatalf("post-timeout recovery failed: v=%d err=%v", v, err)
	}
}

func TestResilientConnKeepsHealthyConnOnNormalSQLErrorAndORA01013(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"ORA-00942 table missing", errors.New("ORA-00942: table or view does not exist")},
		{"ORA-01013 clean cancel", errors.New("ORA-01013: user requested cancel of current operation")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := newResilientConn(&stubConn{
				queryFn: func(context.Context, string) (driver.Rows, error) { return nil, tc.err },
			}, nil, 50*time.Millisecond)

			_, err := rc.QueryContext(context.Background(), "SELECT 1", nil)
			if err != tc.err {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if !rc.IsValid() {
				t.Fatalf("connection should remain valid after %s", tc.name)
			}
		})
	}
}

func TestResilientConnCheckoutPingIdleThreshold(t *testing.T) {
	const threshold = 5 * time.Second

	var nowMu sync.Mutex
	fakeNow := time.Date(2026, 11, 28, 16, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return fakeNow
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		fakeNow = fakeNow.Add(d)
		nowMu.Unlock()
	}

	var pingCalls atomic.Int64
	var failPing atomic.Bool
	var firstConn *stubConn

	sc := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			conn := &stubConn{id: attempt}
			if attempt == 1 {
				firstConn = conn
				conn.pingFn = func(context.Context) error {
					pingCalls.Add(1)
					if failPing.Load() {
						return errors.New("ORA-03113: end-of-file on communication channel")
					}
					return nil
				}
			}
			return newResilientConnWithOptions(&pingableStubConn{stubConn: conn}, nil, 50*time.Millisecond, threshold, nowFn), nil
		},
	}

	db := sql.OpenDB(sc)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	// 1. First query dials fresh connection #1 (no ResetSession on initial dial).
	var v int64
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
		t.Fatalf("initial query failed: v=%d err=%v", v, err)
	}
	if got := pingCalls.Load(); got != 0 {
		t.Fatalf("pingCalls after initial dial = %d, want 0", got)
	}

	// 2. Fresh checkouts within threshold skip redundant PingContext round-trips,
	//    and each healthy query refreshes the activity timestamp.
	for i := 0; i < 4; i++ {
		advance(2 * time.Second) // < 5s threshold since previous healthy activity
		if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
			t.Fatalf("fresh checkout #%d failed: v=%d err=%v", i+1, v, err)
		}
		if got := pingCalls.Load(); got != 0 {
			t.Fatalf("fresh checkout #%d triggered redundant ping (pingCalls=%d)", i+1, got)
		}
	}

	// 3. ExecContext also refreshes healthy activity; subsequent fresh checkout skips ping.
	advance(2 * time.Second)
	if _, err := db.ExecContext(context.Background(), "BEGIN NULL; END;"); err != nil {
		t.Fatalf("ExecContext failed: %v", err)
	}
	advance(3 * time.Second)
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
		t.Fatalf("checkout after ExecContext failed: v=%d err=%v", v, err)
	}
	if got := pingCalls.Load(); got != 0 {
		t.Fatalf("checkout after recent ExecContext triggered redundant ping (pingCalls=%d)", got)
	}

	// 4. Connection idle >= threshold triggers Ping on checkout and updates lastHealthy
	//    so an immediate follow-up checkout skips ping again.
	advance(threshold)
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
		t.Fatalf("idle healthy checkout failed: v=%d err=%v", v, err)
	}
	if got := pingCalls.Load(); got != 1 {
		t.Fatalf("idle checkout pingCalls = %d, want 1", got)
	}
	advance(1 * time.Second)
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
		t.Fatalf("post-idle fresh checkout failed: v=%d err=%v", v, err)
	}
	if got := pingCalls.Load(); got != 1 {
		t.Fatalf("post-idle fresh checkout triggered redundant ping (pingCalls=%d)", got)
	}

	// 5. Connection idle >= threshold whose Ping fails is discarded pre-send and replaced by conn #2.
	advance(threshold + time.Second)
	failPing.Store(true)
	if err := db.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
		t.Fatalf("idle broken checkout did not recover on conn #2: v=%d err=%v", v, err)
	}
	if got := pingCalls.Load(); got != 2 {
		t.Fatalf("pingCalls after broken idle checkout = %d, want 2", got)
	}
	if !firstConn.closed.Load() {
		t.Fatal("broken idle connection #1 was not closed")
	}

	// 6. Explicit db.PingContext always executes driver Ping even when connection is fresh.
	var conn2Pings atomic.Int64
	rc2 := newResilientConnWithOptions(&pingableStubConn{stubConn: &stubConn{
		pingFn: func(context.Context) error {
			conn2Pings.Add(1)
			return nil
		},
	}}, nil, 50*time.Millisecond, threshold, nowFn)
	if err := rc2.Ping(context.Background()); err != nil || conn2Pings.Load() != 1 {
		t.Fatalf("explicit Ping did not probe inner Pinger: pings=%d err=%v", conn2Pings.Load(), err)
	}

	// 7. Buffered Rows.Next / Rows.Close do NOT refresh lastHealthyNano: if the caller
	//    holds rows past threshold before reading/closing, the next checkout still pings.
	var rowClosePings atomic.Int64
	scRows := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			conn := &stubConn{
				id: attempt,
				pingFn: func(context.Context) error {
					rowClosePings.Add(1)
					return nil
				},
			}
			return newResilientConnWithOptions(&pingableStubConn{stubConn: conn}, nil, 50*time.Millisecond, threshold, nowFn), nil
		},
	}
	dbRows := sql.OpenDB(scRows)
	defer func() { _ = dbRows.Close() }()
	dbRows.SetMaxOpenConns(1)
	dbRows.SetMaxIdleConns(1)

	rows, err := dbRows.QueryContext(context.Background(), "SELECT 1 FROM dual")
	if err != nil {
		t.Fatalf("query for rows failed: %v", err)
	}
	// Caller spends longer than threshold consuming buffered rows & closing.
	advance(threshold + time.Second)
	for rows.Next() {
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan failed: %v", err)
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("rows.Close failed: %v", err)
	}
	// Next checkout must ping because last server round-trip was > threshold ago.
	if err := dbRows.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
		t.Fatalf("post-rows-close query failed: v=%d err=%v", v, err)
	}
	if got := rowClosePings.Load(); got != 1 {
		t.Fatalf("rowClosePings = %d, want 1 (buffered Next/Close must not suppress checkout ping)", got)
	}

	// 8. Within-threshold tradeoff: a connection that dies < threshold skips proactive checkout
	//    ping; if its next query fails pre-send (zero bytes written), database/sql discards it
	//    and retries transparently on a fresh connection.
	var withinPings atomic.Int64
	var killConn1 atomic.Bool
	scWithin := &stubConnector{
		connect: func(attempt int64) (driver.Conn, error) {
			conn := &stubConn{
				id: attempt,
				pingFn: func(context.Context) error {
					withinPings.Add(1)
					return nil
				},
				queryFn: func(context.Context, string) (driver.Rows, error) {
					if attempt == 1 && killConn1.Load() {
						return nil, errors.New("ORA-03113: end-of-file on communication channel")
					}
					return &stubRows{val: attempt}, nil
				},
			}
			// Pass a trackedConn over net.Pipe with 0 writes so pre-send error classifies as ErrBadConn.
			c1, c2 := net.Pipe()
			t.Cleanup(func() {
				_ = c1.Close()
				_ = c2.Close()
			})
			tc := &trackedConn{Conn: c1}
			return newResilientConnWithOptions(&pingableStubConn{stubConn: conn}, func() net.Conn { return tc }, 50*time.Millisecond, threshold, nowFn), nil
		},
	}
	dbWithin := sql.OpenDB(scWithin)
	defer func() { _ = dbWithin.Close() }()
	dbWithin.SetMaxOpenConns(1)
	dbWithin.SetMaxIdleConns(1)

	if err := dbWithin.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 1 {
		t.Fatalf("within-threshold initial query failed: v=%d err=%v", v, err)
	}
	killConn1.Store(true)
	advance(1 * time.Second) // < threshold: skips proactive ping
	if err := dbWithin.QueryRowContext(context.Background(), "SELECT 1 FROM dual").Scan(&v); err != nil || v != 2 {
		t.Fatalf("within-threshold pre-send failure did not recover on conn #2: v=%d err=%v", v, err)
	}
	if got := withinPings.Load(); got != 0 {
		t.Fatalf("within-threshold checkout triggered unexpected ping (pings=%d)", got)
	}
}

// TestSilentlyDroppedPoolRecoversOnFirstQuery models a firewall/NAT that forgets
// idle connections: pings on them never answer. One query must recover within the
// bounded ping timeout, and the other dead idle connections must be discarded
// without being probed one by one.
func TestSilentlyDroppedPoolRecoversOnFirstQuery(t *testing.T) {
	health := &networkHealth{}
	var dropped atomic.Int64 // connections up to this attempt number are dead
	var pings atomic.Int64
	sc := &stubConnector{}
	sc.connect = func(attempt int64) (driver.Conn, error) {
		stub := &stubConn{}
		stub.queryFn = func(context.Context, string) (driver.Rows, error) { return &stubRows{}, nil }
		stub.pingFn = func(ctx context.Context) error {
			if attempt <= dropped.Load() {
				pings.Add(1)
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		rc := newResilientConnWithOptions(&pingableStubConn{stub}, nil, time.Millisecond, 0, nil)
		rc.health = health
		rc.pingTimeout = 50 * time.Millisecond
		return rc, nil
	}
	db := sql.OpenDB(sc)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	held := make([]*sql.Conn, 4)
	for i := range held {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held[i] = c
	}
	for _, c := range held {
		_ = c.Close()
	}
	dropped.Store(4)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < 4; i++ {
		rows, err := db.QueryContext(ctx, "SELECT 1 FROM dual")
		if err != nil {
			t.Fatalf("query %d after silent drop: %v", i, err)
		}
		_ = rows.Close()
	}
	if got := pings.Load(); got != 1 {
		t.Fatalf("dead connections probed %d times, want 1", got)
	}
}

// A caller whose own deadline is nearly spent must not mark the whole pool as
// suspect just because the checkout ping could not finish in time.
func TestCallerDeadlineDoesNotMarkNetworkSuspect(t *testing.T) {
	stub := &stubConn{pingFn: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	rc := newResilientConnWithOptions(&pingableStubConn{stub}, nil, time.Millisecond, 0, nil)
	rc.health = &networkHealth{}
	rc.pingTimeout = time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := rc.ResetSession(ctx); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("ResetSession = %v, want ErrBadConn", err)
	}
	if rc.health.suspectNano.Load() != 0 {
		t.Fatal("caller deadline marked the network as suspect")
	}
}

func TestQueryErrorMessages(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, err := range []error{io.EOF, errors.New("ORA-01013: user requested cancel"), driver.ErrBadConn} {
		if got := queryError(expired, err); got != "query timeout exceeded (deadline exceeded)" {
			t.Fatalf("expired deadline with %v: %q", err, got)
		}
	}
	if got := queryError(lateTimerContext{context.Background()}, io.EOF); got != "query timeout exceeded (deadline exceeded)" {
		t.Fatalf("deadline passed, timer not fired yet: %q", got)
	}
	if got := queryError(context.Background(), io.EOF); got != "database connection lost; retry the query" {
		t.Fatalf("lost connection within the deadline: %q", got)
	}

	db := sql.OpenDB(&stubConnector{})
	_ = db.Close()
	_, err := db.QueryContext(context.Background(), "SELECT 1 FROM dual")
	if got := safeError(err); !strings.HasPrefix(got, "datasource settings changed") {
		t.Fatalf("closed pool: %q", got)
	}
}

// lateTimerContext has a deadline in the past while Err is still nil.
type lateTimerContext struct{ context.Context }

func (lateTimerContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }
