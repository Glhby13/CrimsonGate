package plugin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql/driver"
	"fmt"
	"github.com/Glhby13/CrimsonGate/pkg/models"
	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/configurations"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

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
		return nil, fmt.Errorf("invalid Oracle connection descriptor or wallet configuration")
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
				return nil, fmt.Errorf("invalid tlsCACert PEM")
			}
			cfg.RootCAs = roots
		}
		if s.Secrets.TLSClientCert != "" {
			cert, err := tls.X509KeyPair([]byte(s.Secrets.TLSClientCert), []byte(s.Secrets.TLSClientKey))
			if err != nil {
				return nil, fmt.Errorf("invalid TLS client certificate/key")
			}
			cfg.Certificates = []tls.Certificate{cert}
		}
		tlsConfig = cfg
	}
	return &sessionConnector{Connector: c, zone: s.SessionTimeZone, dsn: u.String(), tlsConfig: tlsConfig}, nil
}

type sessionConnector struct {
	driver.Connector
	zone      string
	dsn       string
	tlsConfig *tls.Config
}

func (c *sessionConnector) Connect(ctx context.Context) (driver.Conn, error) {
	base := goora.NewConnector(c.dsn).(*goora.OracleConnector)
	if c.tlsConfig != nil {
		base.WithTLSConfig(c.tlsConfig.Clone())
	}
	conn, err := base.Connect(ctx)
	if err != nil {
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
	return conn, nil
}

var oracleErrorPattern = regexp.MustCompile(`ORA-[0-9]{5}`)

func safeError(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if strings.Contains(s, "unable to decode oracle type TNSType(119)") {
		return "native Oracle JSON requires JSON_SERIALIZE(column RETURNING CLOB) with go-ora v2"
	}
	for code, msg := range map[string]string{"ORA-01017": "authentication failed (ORA-01017): check user/password", "ORA-12514": "unknown service (ORA-12514): check serviceName or descriptor", "ORA-12541": "no listener (ORA-12541): check host and port", "ORA-12154": "cannot resolve connect descriptor (ORA-12154)"} {
		if strings.Contains(s, code) {
			return msg
		}
	}
	if strings.Contains(s, "certificate") || strings.Contains(s, "tls:") {
		return "TLS connection failed: check CA, certificate, hostname and wallet"
	}
	if strings.Contains(s, "context deadline exceeded") {
		return "query timeout exceeded"
	}
	if strings.Contains(s, "context canceled") {
		return "query canceled"
	}
	// Return only an Oracle code, never driver text containing a URL/password/SQL.
	if code := oracleErrorPattern.FindString(s); code != "" {
		return "Oracle error " + code
	}
	return "Oracle operation failed; check connectivity and datasource settings"
}
