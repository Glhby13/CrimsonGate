package plugin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Glhby13/CrimsonGate/pkg/models"
	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/configurations"
)

const (
	defaultBreakGrace        = 500 * time.Millisecond
	defaultDialKeepAlive     = 30 * time.Second
	defaultConnMaxLifetime   = 4 * time.Hour
	defaultConnMaxIdleTime   = 5 * time.Minute
	defaultPingIdleThreshold = 5 * time.Second
	// defaultPingTimeout bounds the checkout probe so a silently dropped connection
	// cannot consume the whole query timeout.
	defaultPingTimeout = 5 * time.Second
)

// networkHealth is shared by all connections of one datasource instance. When one
// of them stops getting answers from the network (firewall/NAT timeout, pulled
// cable), idle connections last used before that moment are discarded at checkout
// instead of each costing one failed query.
type networkHealth struct{ suspectNano atomic.Int64 }

func connector(s *models.PluginSettings) (driver.Connector, error) {
	u := url.URL{Scheme: "oracle", User: url.UserPassword(s.User, s.Secrets.Password), Host: net.JoinHostPort(s.Host, strconv.Itoa(s.Port)), Path: "/" + s.ServiceName}
	q := url.Values{
		"CONNECTION TIMEOUT": {strconv.Itoa(s.QueryTimeoutSeconds)},
		"TIMEOUT":            {strconv.Itoa(s.QueryTimeoutSeconds)},
		"MAX JSON BYTES":     {strconv.Itoa(maxCellBytes + 1)},
		"LOB FETCH":          {"STREAM"},
	}
	if s.ConnectionType == "sid" {
		u.Path = "/"
		q.Set("SID", s.SID)
	}
	if s.ConnectionType == "tns" {
		q.Set("connStr", s.TNSDescriptor)
	}
	if s.TLSMode != "disable" {
		q.Set("SSL", "true")
		q.Set("SSL VERIFY", strconv.FormatBool(s.TLSMode != "tcps-skip-verify"))
	}
	if s.WalletPath != "" {
		q.Set("WALLET", s.WalletPath)
		q.Set("WALLET PASSWORD", s.Secrets.WalletPassword)
	}
	u.RawQuery = q.Encode()
	if _, err := configurations.ParseConfig(u.String()); err != nil {
		// These messages are static (no input echo) and typed so safeError keeps them.
		if s.WalletPath != "" {
			return nil, &sanitizedConnError{msg: "cannot load the Oracle wallet: walletPath must be a directory on the Grafana server containing cwallet.sso, or ewallet.p12 with the correct wallet password"}
		}
		return nil, &sanitizedConnError{msg: "invalid Oracle connection descriptor"}
	}
	c := goora.NewConnector(u.String()).(*goora.OracleConnector)
	var tlsConfig *tls.Config
	if s.TLSMode != "disable" && (s.Secrets.TLSCACert != "" || s.Secrets.TLSClientCert != "") {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: s.TLSMode == "tcps-skip-verify"} // Explicit user opt-in.
		if s.Secrets.TLSCACert != "" {
			roots, err := x509.SystemCertPool()
			if err != nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM([]byte(s.Secrets.TLSCACert)) {
				return nil, &sanitizedConnError{msg: "invalid tlsCACert PEM"}
			}
			cfg.RootCAs = roots
		}
		if s.Secrets.TLSClientCert != "" {
			cert, err := tls.X509KeyPair([]byte(s.Secrets.TLSClientCert), []byte(s.Secrets.TLSClientKey))
			if err != nil {
				return nil, &sanitizedConnError{msg: "invalid TLS client certificate/key"}
			}
			cfg.Certificates = []tls.Certificate{cert}
		}
		tlsConfig = cfg
	}
	return &sessionConnector{
		Connector:      c,
		zone:           s.SessionTimeZone,
		dsn:            u.String(),
		tlsConfig:      tlsConfig,
		tlsEnabled:     s.TLSMode != "disable",
		walletIgnored:  tlsConfig != nil && s.WalletPath != "",
		health:         &networkHealth{},
		connectTimeout: time.Duration(s.QueryTimeoutSeconds) * time.Second,
	}, nil
}

type sessionConnector struct {
	driver.Connector
	zone           string
	dsn            string
	tlsConfig      *tls.Config
	tlsEnabled     bool
	walletIgnored  bool // PEM settings replace the TLS config, so the wallet's certificates are unused
	connectTimeout time.Duration
	health         *networkHealth
}

// trackedConn wraps a dialed net.Conn to count bytes written to the wire
// (enabling pre-send error classification) and ensure Close is idempotent.
type trackedConn struct {
	net.Conn
	writes    atomic.Uint64
	closeOnce sync.Once
	closeErr  error
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.writes.Add(uint64(n))
	}
	return n, err
}

func (c *trackedConn) writeCount() uint64 {
	return c.writes.Load()
}

func (c *trackedConn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.Conn.Close()
	})
	return c.closeErr
}

type trackedDialer struct {
	dialer net.Dialer
	mu     sync.Mutex
	conn   *trackedConn
}

func (d *trackedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := d.dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: conn}
	d.mu.Lock()
	d.conn = tc
	d.mu.Unlock()
	// The deadline may have passed before the socket was visible to Connect's watcher.
	if err := ctx.Err(); err != nil {
		_ = tc.Close()
		return nil, err
	}
	return tc, nil
}

func (d *trackedDialer) currentConn() net.Conn {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil {
		return nil
	}
	return d.conn
}

// Connect bounds the whole logon by connectTimeout. database/sql opens pool
// connections with a context that has no deadline, and the driver sets no read
// deadline during the TLS handshake, so a silent peer would otherwise hold a
// pool slot until the plugin restarts.
func (c *sessionConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.connectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.connectTimeout)
		defer cancel()
	}
	td := &trackedDialer{dialer: net.Dialer{Timeout: c.connectTimeout, KeepAlive: defaultDialKeepAlive}}
	// Closing the raw socket is the only thing that unblocks a pending handshake.
	release := context.AfterFunc(ctx, func() {
		if nc := td.currentConn(); nc != nil {
			_ = nc.Close()
		}
	})
	conn, err := c.connect(ctx, td)
	if !release() && ctx.Err() != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, ctx.Err()
	}
	return conn, err
}

func (c *sessionConnector) connect(ctx context.Context, td *trackedDialer) (driver.Conn, error) {
	base := goora.NewConnector(c.dsn).(*goora.OracleConnector)
	if c.tlsConfig != nil {
		base.WithTLSConfig(c.tlsConfig.Clone())
	}
	base.Dialer(td)
	conn, err := base.Connect(ctx)
	if err != nil {
		// A plain-text listener drops a TLS ClientHello without a readable error; point at the likely cause.
		if c.tlsEnabled && isBrokenConnErr(err) {
			return nil, &sanitizedConnError{msg: "connection closed during the TLS (TCPS) handshake: check that the port is a TCPS listener (usually 2484), that tlsMode matches the listener, and that a client certificate and key are set if the listener requires mutual TLS"}
		}
		if c.walletIgnored && isTLSErr(err) {
			return nil, &sanitizedConnError{msg: "TLS connection failed: PEM certificate settings replace the Oracle wallet certificates; use either the wallet or PEM certificates"}
		}
		return nil, err
	}
	if c.zone != "" {
		e, ok := conn.(driver.ExecerContext)
		if !ok {
			_ = conn.Close()
			return nil, fmt.Errorf("driver cannot initialize session")
		}
		_, err = e.ExecContext(ctx, "ALTER SESSION SET TIME_ZONE = '"+c.zone+"'", nil)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	rc := newResilientConn(conn, td.currentConn, defaultBreakGrace)
	rc.health = c.health
	return rc, nil
}

// resilientConn wraps a driver.Conn so dead/reset idle connections are detected
// at checkout (ResetSession) or proven pre-send failures return driver.ErrBadConn
// (allowing database/sql to discard and dial a fresh connection without replaying
// already-transmitted statements), and blackholed sockets unblock promptly after
// ctx expires during execution or row fetching.
type resilientConn struct {
	inner             driver.Conn
	netConn           func() net.Conn
	breakGrace        time.Duration
	pingIdleThreshold time.Duration
	now               func() time.Time
	lastHealthyNano   atomic.Int64
	bad               atomic.Bool
	rawCloseOnce      sync.Once
	closeOnce         sync.Once
	closeErr          error
	watchMu           sync.Mutex
	activeStop        func()
	health            *networkHealth
	pingTimeout       time.Duration
}

var (
	_ driver.Conn               = (*resilientConn)(nil)
	_ driver.ConnBeginTx        = (*resilientConn)(nil)
	_ driver.ConnPrepareContext = (*resilientConn)(nil)
	_ driver.ExecerContext      = (*resilientConn)(nil)
	_ driver.QueryerContext     = (*resilientConn)(nil)
	_ driver.Pinger             = (*resilientConn)(nil)
	_ driver.NamedValueChecker  = (*resilientConn)(nil)
	_ driver.SessionResetter    = (*resilientConn)(nil)
	_ driver.Validator          = (*resilientConn)(nil)
)

func newResilientConn(inner driver.Conn, netConn func() net.Conn, breakGrace time.Duration) *resilientConn {
	return newResilientConnWithOptions(inner, netConn, breakGrace, defaultPingIdleThreshold, time.Now)
}

func newResilientConnWithOptions(inner driver.Conn, netConn func() net.Conn, breakGrace, pingIdleThreshold time.Duration, nowFn func() time.Time) *resilientConn {
	if breakGrace <= 0 {
		breakGrace = defaultBreakGrace
	}
	if pingIdleThreshold < 0 {
		pingIdleThreshold = defaultPingIdleThreshold
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	rc := &resilientConn{
		inner:             inner,
		netConn:           netConn,
		breakGrace:        breakGrace,
		pingIdleThreshold: pingIdleThreshold,
		now:               nowFn,
		pingTimeout:       defaultPingTimeout,
	}
	rc.markHealthy()
	return rc
}

func (c *resilientConn) markHealthy() {
	c.lastHealthyNano.Store(c.now().UnixNano())
}

// markNetworkSuspect records that the network stopped answering just now.
func (c *resilientConn) markNetworkSuspect() {
	if c.health != nil {
		c.health.suspectNano.Store(c.now().UnixNano())
	}
}

// predatesNetworkFailure reports whether this connection has not been proven alive
// since another connection of the same datasource hit a network failure.
func (c *resilientConn) predatesNetworkFailure() bool {
	if c.health == nil {
		return false
	}
	suspect := c.health.suspectNano.Load()
	return suspect != 0 && c.lastHealthyNano.Load() < suspect
}

func (c *resilientConn) shouldPingOnCheckout() bool {
	if c.pingIdleThreshold <= 0 {
		return true
	}
	last := c.lastHealthyNano.Load()
	if last == 0 {
		return true
	}
	idle := c.now().Sub(time.Unix(0, last))
	// Clock skew backwards or idle past threshold forces a health probe.
	return idle < 0 || idle >= c.pingIdleThreshold
}

func (c *resilientConn) writeCounter() (uint64, bool) {
	if c.netConn == nil {
		return 0, false
	}
	nc := c.netConn()
	if nc == nil {
		return 0, false
	}
	if tc, ok := nc.(interface{ writeCount() uint64 }); ok {
		return tc.writeCount(), true
	}
	return 0, false
}

func (c *resilientConn) closeRawNetConn() {
	c.rawCloseOnce.Do(func() {
		if c.netConn == nil {
			return
		}
		if nc := c.netConn(); nc != nil {
			_ = nc.SetDeadline(time.Now())
			_ = nc.Close()
		}
	})
}

func (c *resilientConn) stopActiveWatch() {
	c.watchMu.Lock()
	stop := c.activeStop
	c.activeStop = nil
	c.watchMu.Unlock()
	if stop != nil {
		stop()
	}
}

func (c *resilientConn) Prepare(query string) (driver.Stmt, error) {
	if c.bad.Load() {
		return nil, driver.ErrBadConn
	}
	stmt, err := c.inner.Prepare(query)
	if err != nil {
		return nil, c.classifyErr(context.Background(), err, true)
	}
	return stmt, nil
}

func (c *resilientConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.bad.Load() {
		return nil, driver.ErrBadConn
	}
	if pc, ok := c.inner.(driver.ConnPrepareContext); ok {
		stop := c.watchContext(ctx)
		stmt, err := pc.PrepareContext(ctx, query)
		stop()
		if err != nil {
			return nil, c.classifyErr(ctx, err, true)
		}
		return stmt, nil
	}
	return c.Prepare(query)
}

func (c *resilientConn) Close() error {
	c.closeOnce.Do(func() {
		c.stopActiveWatch()
		// If the connection is already known to be broken or timed out, sever the
		// underlying TCP socket first so go-ora's Logoff() cannot block on a paused peer.
		if c.bad.Load() {
			c.closeRawNetConn()
		}
		c.closeErr = c.inner.Close()
	})
	return c.closeErr
}

func (c *resilientConn) Begin() (driver.Tx, error) {
	if c.bad.Load() {
		return nil, driver.ErrBadConn
	}
	writesBefore, tracked := c.writeCounter()
	tx, err := c.inner.Begin() //nolint:staticcheck // Implements driver.Conn.
	if err != nil {
		writesAfter, trackedAfter := c.writeCounter()
		preSend := tracked && trackedAfter && writesAfter == writesBefore
		return nil, c.classifyErr(context.Background(), err, preSend)
	}
	c.markHealthy()
	return tx, nil
}

func (c *resilientConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.bad.Load() {
		return nil, driver.ErrBadConn
	}
	if bt, ok := c.inner.(driver.ConnBeginTx); ok {
		writesBefore, tracked := c.writeCounter()
		stop := c.watchContext(ctx)
		tx, err := bt.BeginTx(ctx, opts)
		stop()
		if err != nil {
			writesAfter, trackedAfter := c.writeCounter()
			preSend := tracked && trackedAfter && writesAfter == writesBefore
			return nil, c.classifyErr(ctx, err, preSend)
		}
		c.markHealthy()
		return tx, nil
	}
	return c.Begin()
}

func (c *resilientConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.bad.Load() {
		return nil, driver.ErrBadConn
	}
	qc, ok := c.inner.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	writesBefore, tracked := c.writeCounter()
	stop := c.watchContext(ctx)
	rows, err := qc.QueryContext(ctx, query, args)
	if err != nil {
		stop()
		writesAfter, trackedAfter := c.writeCounter()
		preSend := tracked && trackedAfter && writesAfter == writesBefore
		return nil, c.classifyErr(ctx, err, preSend)
	}
	c.markHealthy()
	if rows == nil {
		stop()
		return nil, nil
	}
	return &resilientRows{
		inner: rows,
		conn:  c,
		ctx:   ctx,
		stop:  stop,
	}, nil
}

func (c *resilientConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.bad.Load() {
		return nil, driver.ErrBadConn
	}
	ec, ok := c.inner.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	writesBefore, tracked := c.writeCounter()
	stop := c.watchContext(ctx)
	res, err := ec.ExecContext(ctx, query, args)
	stop()
	if err != nil {
		writesAfter, trackedAfter := c.writeCounter()
		preSend := tracked && trackedAfter && writesAfter == writesBefore
		return nil, c.classifyErr(ctx, err, preSend)
	}
	c.markHealthy()
	return res, nil
}

func (c *resilientConn) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.bad.Load() {
		return driver.ErrBadConn
	}
	p, ok := c.inner.(driver.Pinger)
	if !ok {
		return nil
	}
	stop := c.watchContext(ctx)
	err := p.Ping(ctx)
	stop()
	if err != nil {
		return c.classifyErr(ctx, err, true)
	}
	c.markHealthy()
	return nil
}

func (c *resilientConn) CheckNamedValue(nv *driver.NamedValue) error {
	if nvc, ok := c.inner.(driver.NamedValueChecker); ok {
		return nvc.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *resilientConn) ResetSession(ctx context.Context) error {
	if c.bad.Load() {
		return driver.ErrBadConn
	}
	if sr, ok := c.inner.(driver.SessionResetter); ok {
		if err := sr.ResetSession(ctx); err != nil {
			c.bad.Store(true)
			return driver.ErrBadConn
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if c.predatesNetworkFailure() {
		c.bad.Store(true)
		return driver.ErrBadConn
	}
	// Probe idle connections past pingIdleThreshold before statement dispatch so
	// broken idle sessions (e.g. DB stop/restart) are discarded at checkout while
	// fresh checkouts after recent server round-trips skip redundant pings.
	// Tradeoff: a connection that dies within pingIdleThreshold skips this proactive
	// ping and instead surfaces its error on the next operation (pre-send errors still
	// return driver.ErrBadConn so database/sql retries transparently on a fresh conn).
	if c.shouldPingOnCheckout() {
		if p, ok := c.inner.(driver.Pinger); ok {
			if ctx == nil {
				ctx = context.Background()
			}
			pingCtx, cancel := context.WithTimeout(ctx, c.pingTimeout)
			defer cancel()
			stop := c.watchContext(pingCtx)
			err := p.Ping(pingCtx)
			stop()
			if err != nil {
				c.bad.Store(true)
				// Only the probe's own limit says something about the network; a caller
				// that arrived with its deadline almost spent does not.
				if ctx.Err() == nil && (errors.Is(pingCtx.Err(), context.DeadlineExceeded) || isTimeoutErr(err)) {
					c.markNetworkSuspect()
				}
				return driver.ErrBadConn
			}
			c.markHealthy()
		}
	}
	return nil
}

func (c *resilientConn) IsValid() bool {
	if c.bad.Load() {
		return false
	}
	if v, ok := c.inner.(driver.Validator); ok && !v.IsValid() {
		c.bad.Store(true)
		return false
	}
	if sr, ok := c.inner.(driver.SessionResetter); ok && sr.ResetSession(context.Background()) != nil {
		c.bad.Store(true)
		return false
	}
	return true
}

func (c *resilientConn) watchContext(ctx context.Context) func() {
	if ctx == nil || ctx.Done() == nil || c.netConn == nil {
		return func() {}
	}
	done := make(chan struct{})
	exited := make(chan struct{})
	grace := c.breakGrace
	go func() {
		defer close(exited)
		select {
		case <-done:
			return
		case <-ctx.Done():
			timer := time.NewTimer(grace)
			defer timer.Stop()
			select {
			case <-done:
				return
			case <-timer.C:
				c.bad.Store(true)
				// No answer to the break request within the grace period.
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					c.markNetworkSuspect()
				}
				// Close the raw socket rather than only setting a deadline so
				// subsequent driver SetDeadline calls cannot extend the hang.
				c.closeRawNetConn()
			}
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			<-exited
			c.watchMu.Lock()
			c.activeStop = nil
			c.watchMu.Unlock()
		})
	}
	c.watchMu.Lock()
	c.activeStop = stop
	c.watchMu.Unlock()
	return stop
}

type resilientRows struct {
	inner     driver.Rows
	conn      *resilientConn
	ctx       context.Context
	stop      func()
	closeOnce sync.Once
	closeErr  error
}

var (
	_ driver.Rows                           = (*resilientRows)(nil)
	_ driver.RowsNextResultSet              = (*resilientRows)(nil)
	_ driver.RowsColumnTypeScanType         = (*resilientRows)(nil)
	_ driver.RowsColumnTypeDatabaseTypeName = (*resilientRows)(nil)
	_ driver.RowsColumnTypeLength           = (*resilientRows)(nil)
	_ driver.RowsColumnTypeNullable         = (*resilientRows)(nil)
	_ driver.RowsColumnTypePrecisionScale   = (*resilientRows)(nil)
)

func (r *resilientRows) Columns() []string {
	return r.inner.Columns()
}

func (r *resilientRows) Close() error {
	r.closeOnce.Do(func() {
		defer r.stop()
		if r.conn.bad.Load() {
			r.conn.closeRawNetConn()
		}
		r.closeErr = r.inner.Close()
	})
	return r.closeErr
}

func (r *resilientRows) Next(dest []driver.Value) error {
	if r.ctx != nil && r.ctx.Err() != nil {
		r.conn.bad.Store(true)
		return r.ctx.Err()
	}
	err := r.inner.Next(dest)
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		if r.ctx != nil && r.ctx.Err() != nil {
			r.conn.bad.Store(true)
			return r.ctx.Err()
		}
		return io.EOF
	}
	return r.conn.classifyErr(r.ctx, err, false)
}

func (r *resilientRows) HasNextResultSet() bool {
	if nrs, ok := r.inner.(driver.RowsNextResultSet); ok {
		return nrs.HasNextResultSet()
	}
	return false
}

func (r *resilientRows) NextResultSet() error {
	nrs, ok := r.inner.(driver.RowsNextResultSet)
	if !ok {
		return io.EOF
	}
	if r.ctx != nil && r.ctx.Err() != nil {
		r.conn.bad.Store(true)
		return r.ctx.Err()
	}
	err := nrs.NextResultSet()
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	return r.conn.classifyErr(r.ctx, err, false)
}

func (r *resilientRows) ColumnTypeScanType(index int) reflect.Type {
	if ct, ok := r.inner.(driver.RowsColumnTypeScanType); ok {
		return ct.ColumnTypeScanType(index)
	}
	return reflect.TypeFor[any]()
}

func (r *resilientRows) ColumnTypeDatabaseTypeName(index int) string {
	if ct, ok := r.inner.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return ct.ColumnTypeDatabaseTypeName(index)
	}
	return ""
}

func (r *resilientRows) ColumnTypeLength(index int) (int64, bool) {
	if ct, ok := r.inner.(driver.RowsColumnTypeLength); ok {
		return ct.ColumnTypeLength(index)
	}
	return 0, false
}

func (r *resilientRows) ColumnTypeNullable(index int) (bool, bool) {
	if ct, ok := r.inner.(driver.RowsColumnTypeNullable); ok {
		return ct.ColumnTypeNullable(index)
	}
	return false, false
}

func (r *resilientRows) ColumnTypePrecisionScale(index int) (int64, int64, bool) {
	if ct, ok := r.inner.(driver.RowsColumnTypePrecisionScale); ok {
		return ct.ColumnTypePrecisionScale(index)
	}
	return 0, 0, false
}

type sanitizedConnError struct {
	msg string
}

func (e *sanitizedConnError) Error() string {
	return e.msg
}

func (c *resilientConn) classifyErr(ctx context.Context, err error, preSend bool) error {
	if err == nil {
		return nil
	}
	// Clean server-side cancellation leaves the TNS session synchronized and reusable.
	if strings.Contains(err.Error(), "ORA-01013") {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		c.bad.Store(true)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			c.markNetworkSuspect()
		}
		return ctx.Err()
	}
	if isTimeoutErr(err) {
		c.bad.Store(true)
		c.markNetworkSuspect()
		return err
	}
	if isBrokenConnErr(err) {
		c.bad.Store(true)
		if preSend {
			return driver.ErrBadConn
		}
		return &sanitizedConnError{msg: safeError(err)}
	}
	return err
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "context deadline exceeded") ||
		strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "connection timed out") ||
		strings.Contains(lower, "operation timed out")
}

func isBrokenConnErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	s := err.Error()
	for _, code := range []string{
		"ORA-00028", "ORA-01012", "ORA-01033", "ORA-01034", "ORA-01089",
		"ORA-03113", "ORA-03114", "ORA-03135", "ORA-12537", "ORA-12547", "ORA-12571",
	} {
		if strings.Contains(s, code) {
			return true
		}
	}
	lower := strings.ToLower(s)
	return strings.Contains(lower, "connection reset by peer") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "use of closed network connection") ||
		strings.Contains(lower, "unexpected eof")
}

var oracleErrorPattern = regexp.MustCompile(`ORA-[0-9]{5}`)

var knownOracleErrors = map[string]string{
	"ORA-00028": "database session terminated (ORA-00028): retry the query",
	"ORA-01012": "not logged on to Oracle (ORA-01012): retry the query",
	"ORA-01013": "query canceled or timed out (ORA-01013)",
	"ORA-01017": "authentication failed (ORA-01017): check user/password",
	"ORA-01033": "database is starting up or shutting down (ORA-01033): retry shortly",
	"ORA-01034": "Oracle database unavailable (ORA-01034): instance is not running",
	"ORA-01089": "database is shutting down (ORA-01089): retry shortly",
	"ORA-03113": "database connection lost (ORA-03113): retry the query",
	"ORA-03114": "not connected to Oracle (ORA-03114): retry the query",
	"ORA-03135": "database connection lost (ORA-03135): retry the query",
	"ORA-12154": "cannot resolve connect descriptor (ORA-12154)",
	"ORA-12170": "connection timeout (ORA-12170): check host, port, and firewall",
	"ORA-12514": "unknown service (ORA-12514): check serviceName or descriptor",
	"ORA-12537": "database connection closed (ORA-12537): retry the query",
	"ORA-12541": "no listener (ORA-12541): check host and port",
	"ORA-12545": "cannot reach database host (ORA-12545): check host and network",
	"ORA-12547": "database connection lost (ORA-12547): retry the query",
	"ORA-12571": "database connection lost (ORA-12571): retry the query",
	"ORA-28000": "account is locked (ORA-28000): contact your DBA to unlock the account",
	"ORA-28001": "password has expired (ORA-28001): update the database user password",
	"ORA-28002": "password will expire soon (ORA-28002): update the database user password",
	// SQL authoring errors: static text only (driver text may echo SQL or identifiers).
	"ORA-00900": "invalid SQL statement (ORA-00900)",
	"ORA-00904": "invalid identifier (ORA-00904): a column or function name does not exist or is misspelled",
	"ORA-00907": "missing right parenthesis (ORA-00907)",
	"ORA-00911": "invalid character (ORA-00911): remove stray characters such as a leading BOM or unquoted symbols",
	"ORA-00918": "column ambiguously defined (ORA-00918): qualify it with the table alias",
	"ORA-00923": "FROM keyword not found where expected (ORA-00923)",
	"ORA-00932": "inconsistent data types (ORA-00932)",
	"ORA-00933": "SQL command not properly ended (ORA-00933)",
	"ORA-00936": "missing expression (ORA-00936): check empty IN () lists and unresolved variables",
	"ORA-00942": "table or view does not exist, or the user has no access (ORA-00942)",
	"ORA-00979": "not a GROUP BY expression (ORA-00979)",
	"ORA-01031": "insufficient privileges (ORA-01031)",
	"ORA-01722": "invalid number (ORA-01722)",
	"ORA-01756": "quoted string not properly terminated (ORA-01756)",
	"ORA-01789": "query block has incorrect number of result columns (ORA-01789)",
	"ORA-01843": "not a valid month (ORA-01843)",
	"ORA-01861": "literal does not match format string (ORA-01861)",
	"ORA-28860": "TLS connection failed (ORA-28860): check CA, certificate, hostname and wallet",
	"ORA-29024": "TLS certificate validation failed (ORA-29024): check CA, certificate, hostname and wallet",
}

func isTLSErr(err error) bool {
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "certificate") || strings.Contains(lower, "tls:") || strings.Contains(lower, "x509:")
}

// queryError reports an expired query deadline as a timeout: depending on which
// side noticed first, the driver returns a cancel, a lost connection or a socket
// error for the same slow statement.
func queryError(ctx context.Context, err error) string {
	// Compare the clock too: a socket error can arrive a few milliseconds after the
	// deadline but before the context's timer has marked it as expired.
	deadline, ok := ctx.Deadline()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || ok && !time.Now().Before(deadline) {
		return safeError(context.DeadlineExceeded)
	}
	return safeError(err)
}

func safeError(err error) string {
	if err == nil {
		return ""
	}
	var se *sanitizedConnError
	if errors.As(err, &se) {
		return se.msg
	}
	s := err.Error()
	// database/sql returns this to callers still waiting for a connection when the
	// instance is disposed after the datasource settings changed.
	if s == "sql: database is closed" {
		return "datasource settings changed while the query was waiting: run it again"
	}
	if strings.Contains(s, "unable to decode oracle type TNSType(119)") {
		return "native Oracle JSON requires JSON_SERIALIZE(column RETURNING CLOB) with go-ora v2"
	}
	// Deterministic lookup in order of appearance in the error string.
	codes := oracleErrorPattern.FindAllString(s, -1)
	for _, code := range codes {
		if msg, ok := knownOracleErrors[code]; ok {
			return msg
		}
	}
	lower := strings.ToLower(s)
	if isTLSErr(err) {
		return "TLS connection failed: check CA, certificate, hostname and wallet"
	}
	if isTimeoutErr(err) {
		return "query timeout exceeded (deadline exceeded)"
	}
	if errors.Is(err, context.Canceled) || strings.Contains(lower, "context canceled") {
		return "query canceled"
	}
	if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(lower, "connection refused") {
		return "cannot connect to Oracle listener: connection refused; check host and port"
	}
	if strings.Contains(lower, "no such host") {
		return "cannot resolve database host; check host setting"
	}
	if isBrokenConnErr(err) {
		return "database connection lost; retry the query"
	}
	// Return only an Oracle code, never driver text containing a URL/password/SQL.
	if len(codes) > 0 {
		return "Oracle error " + codes[0]
	}
	return "Oracle operation failed; check connectivity and datasource settings"
}
