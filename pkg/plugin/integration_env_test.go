package plugin

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Glhby13/CrimsonGate/pkg/models"
)

type oracleVersionSpec struct {
	Slot           string
	EnvPrefix      string
	AliasPrefixes  []string
	DefaultService string
	ExpectedMajor  int
}

var oracleMatrixSpecs = []oracleVersionSpec{
	{Slot: "11g", EnvPrefix: "CG_IT_11G_", DefaultService: "XE", ExpectedMajor: 11},
	{Slot: "19c", EnvPrefix: "CG_IT_19C_", DefaultService: "ORCLPDB1", ExpectedMajor: 19},
	{Slot: "21c", EnvPrefix: "CG_IT_21C_", DefaultService: "XEPDB1", ExpectedMajor: 21},
	{Slot: "26ai", EnvPrefix: "CG_IT_26AI_", AliasPrefixes: []string{"CG_IT_23AI_"}, DefaultService: "FREEPDB1", ExpectedMajor: 23},
}

type integrationTCPSConfig struct {
	Configured        bool
	RequireClientCert bool
	RawDSN            string
	Host              string
	Port              int
	ConnectionType    string
	ServiceName       string
	SID               string
	TNSDescriptor     string
	WalletPath        string
	WalletPassword    string
	CACert            string
	ClientCert        string
	ClientKey         string
}

type integrationTarget struct {
	Slot             string
	EnvPrefix        string
	Configured       bool
	Required         bool
	SkipVersionCheck bool
	RawDSN           string
	Settings         *models.PluginSettings
	TCPS             integrationTCPSConfig
	ConfigErr        error
}

func isTruthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func isFalsyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "no", "off":
		return true
	default:
		return false
	}
}

func firstNonEmptyEnv(getenv func(string) string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// readPEMFromEnvOrFile loads inline PEM text or reads an explicit certificate/key file.
// It strictly refuses to read any .env* path so credential files are never opened.
func readPEMFromEnvOrFile(inlineVal, filePath string) (string, error) {
	if strings.TrimSpace(inlineVal) != "" {
		return inlineVal, nil
	}
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return "", nil
	}
	base := strings.ToLower(filepath.Base(filePath))
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return "", fmt.Errorf("refusing to read .env file for TLS material")
	}
	b, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("cannot read TLS PEM file")
	}
	return string(b), nil
}

// parseDSNToSettings extracts PluginSettings from a go-ora URL without ever logging or returning the URL.
func parseDSNToSettings(rawDSN string) (*models.PluginSettings, error) {
	u, err := url.Parse(strings.TrimSpace(rawDSN))
	if err != nil || !strings.EqualFold(u.Scheme, "oracle") {
		return nil, fmt.Errorf("invalid integration oracle DSN scheme or syntax")
	}
	user := ""
	pass := ""
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	host := u.Hostname()
	port := 1521
	if p := u.Port(); p != "" {
		parsed, pErr := strconv.Atoi(p)
		if pErr != nil || parsed < 1 || parsed > 65535 {
			return nil, fmt.Errorf("invalid integration DSN port")
		}
		port = parsed
	}
	q := u.Query()
	connStr := strings.TrimSpace(q.Get("connStr"))
	sid := strings.TrimSpace(q.Get("SID"))
	service := strings.TrimPrefix(u.Path, "/")
	connType := "serviceName"
	switch {
	case connStr != "":
		connType = "tns"
	case sid != "" && service == "":
		connType = "sid"
	}
	tlsMode := "disable"
	if strings.EqualFold(q.Get("SSL"), "true") || strings.EqualFold(q.Get("SSL"), "enable") {
		if strings.EqualFold(q.Get("SSL VERIFY"), "false") {
			tlsMode = "tcps-skip-verify"
		} else {
			tlsMode = "tcps"
		}
	}
	s := &models.PluginSettings{
		Host:                   host,
		Port:                   port,
		ConnectionType:         connType,
		ServiceName:            service,
		SID:                    sid,
		TNSDescriptor:          connStr,
		User:                   user,
		TLSMode:                tlsMode,
		WalletPath:             q.Get("WALLET"),
		MaxOpenConns:           2,
		MaxIdleConns:           1,
		ConnMaxLifetimeSeconds: 300,
		QueryTimeoutSeconds:    20,
		MaxRows:                10000,
		Secrets: models.SecretPluginSettings{
			Password:       pass,
			WalletPassword: q.Get("WALLET PASSWORD"),
		},
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

func resolvePrefix(getenv func(string) string, spec oracleVersionSpec) string {
	probes := []string{"DSN", "HOST", "PORT", "USER", "USERNAME", "PASSWORD", "PASS", "SERVICE", "SERVICE_NAME", "SID", "TNS", "TNS_DESCRIPTOR", "ENABLED"}
	for _, sfx := range probes {
		if strings.TrimSpace(getenv(spec.EnvPrefix+sfx)) != "" {
			return spec.EnvPrefix
		}
	}
	for _, alias := range spec.AliasPrefixes {
		for _, sfx := range probes {
			if strings.TrimSpace(getenv(alias+sfx)) != "" {
				return alias
			}
		}
	}
	return spec.EnvPrefix
}

func loadIntegrationTargets(getenv func(string) string) []integrationTarget {
	requireAll := isTruthyEnv(getenv("CG_IT_REQUIRE_ALL"))
	requiredSet := map[string]bool{}
	for _, item := range strings.Split(getenv("CG_IT_REQUIRED"), ",") {
		k := strings.ToLower(strings.TrimSpace(item))
		if k == "23ai" {
			k = "26ai"
		}
		if k != "" {
			if !slices.Contains([]string{"11g", "19c", "21c", "26ai"}, k) {
				return []integrationTarget{{ConfigErr: fmt.Errorf("unknown CG_IT_REQUIRED slot %q", k)}}
			}
			requiredSet[k] = true
		}
	}

	out := make([]integrationTarget, 0, len(oracleMatrixSpecs))
	for _, spec := range oracleMatrixSpecs {
		pfx := resolvePrefix(getenv, spec)
		tgt := integrationTarget{
			Slot:             spec.Slot,
			EnvPrefix:        spec.EnvPrefix,
			Required:         requireAll || requiredSet[spec.Slot],
			SkipVersionCheck: isTruthyEnv(getenv(pfx + "SKIP_VERSION_CHECK")),
		}
		if isFalsyEnv(getenv(pfx + "ENABLED")) {
			out = append(out, tgt)
			continue
		}

		rawDSN := strings.TrimSpace(getenv(pfx + "DSN"))
		host := strings.TrimSpace(getenv(pfx + "HOST"))
		portStr := strings.TrimSpace(getenv(pfx + "PORT"))
		service := firstNonEmptyEnv(getenv, pfx+"SERVICE_NAME", pfx+"SERVICE")
		sid := strings.TrimSpace(getenv(pfx + "SID"))
		tns := firstNonEmptyEnv(getenv, pfx+"TNS_DESCRIPTOR", pfx+"TNS")
		verUser := firstNonEmptyEnv(getenv, pfx+"USER", pfx+"USERNAME")
		verPass := firstNonEmptyEnv(getenv, pfx+"PASSWORD", pfx+"PASS")

		hasEndpointHint := host != "" || portStr != "" || service != "" || sid != "" || tns != "" || verUser != "" || verPass != ""
		if rawDSN == "" && !hasEndpointHint {
			out = append(out, tgt)
			continue
		}

		tgt.Configured = true
		if rawDSN != "" {
			tgt.RawDSN = rawDSN
			s, err := parseDSNToSettings(rawDSN)
			if err != nil {
				tgt.ConfigErr = err
				out = append(out, tgt)
				continue
			}
			tgt.Settings = s
		} else {
			if host == "" {
				host = firstNonEmptyEnv(getenv, "CG_IT_HOST")
				if host == "" {
					host = "127.0.0.1"
				}
			}
			port := 1521
			if portStr != "" {
				parsed, err := strconv.Atoi(portStr)
				if err != nil || parsed < 1 || parsed > 65535 {
					tgt.ConfigErr = fmt.Errorf("invalid %sPORT", pfx)
					out = append(out, tgt)
					continue
				}
				port = parsed
			}
			user := verUser
			if user == "" {
				user = firstNonEmptyEnv(getenv, "CG_IT_USER", "CG_IT_USERNAME")
				if user == "" {
					user = "GRAFANA_RO"
				}
			}
			pass := verPass
			if pass == "" {
				pass = firstNonEmptyEnv(getenv, "CG_IT_PASSWORD", "CG_IT_PASS")
			}
			connType := strings.TrimSpace(getenv(pfx + "CONNECTION_TYPE"))
			if connType == "" {
				switch {
				case tns != "":
					connType = "tns"
				case sid != "" && service == "":
					connType = "sid"
				default:
					connType = "serviceName"
				}
			}
			if connType == "serviceName" && service == "" {
				service = spec.DefaultService
			}
			if connType == "sid" && sid == "" {
				sid = spec.DefaultService
			}
			tlsMode := firstNonEmptyEnv(getenv, pfx+"TLS_MODE")
			if tlsMode == "" {
				tlsMode = "disable"
			}
			caCert, err := readPEMFromEnvOrFile(getenv(pfx+"TLS_CA_CERT"), getenv(pfx+"TLS_CA_FILE"))
			if err != nil {
				tgt.ConfigErr = err
				out = append(out, tgt)
				continue
			}
			clientCert, err := readPEMFromEnvOrFile(getenv(pfx+"TLS_CLIENT_CERT"), getenv(pfx+"TLS_CLIENT_CERT_FILE"))
			if err != nil {
				tgt.ConfigErr = err
				out = append(out, tgt)
				continue
			}
			clientKey, err := readPEMFromEnvOrFile(getenv(pfx+"TLS_CLIENT_KEY"), getenv(pfx+"TLS_CLIENT_KEY_FILE"))
			if err != nil {
				tgt.ConfigErr = err
				out = append(out, tgt)
				continue
			}

			s := &models.PluginSettings{
				Host:                   host,
				Port:                   port,
				ConnectionType:         connType,
				ServiceName:            service,
				SID:                    sid,
				TNSDescriptor:          tns,
				User:                   user,
				TLSMode:                tlsMode,
				WalletPath:             strings.TrimSpace(getenv(pfx + "WALLET_PATH")),
				SessionTimeZone:        firstNonEmptyEnv(getenv, pfx+"SESSION_TIME_ZONE", pfx+"TIME_ZONE"),
				MaxOpenConns:           2,
				MaxIdleConns:           1,
				ConnMaxLifetimeSeconds: 300,
				QueryTimeoutSeconds:    20,
				MaxRows:                10000,
				Secrets: models.SecretPluginSettings{
					Password:       pass,
					WalletPassword: getenv(pfx + "WALLET_PASSWORD"),
					TLSCACert:      caCert,
					TLSClientCert:  clientCert,
					TLSClientKey:   clientKey,
				},
			}
			if err := s.Validate(); err != nil {
				tgt.ConfigErr = err
				out = append(out, tgt)
				continue
			}
			tgt.Settings = s
		}

		tcpsCfg, err := loadTCPSConfig(getenv, pfx, spec.Slot, tgt.Settings)
		if err != nil {
			tgt.ConfigErr = err
			out = append(out, tgt)
			continue
		}
		tcpsCfg.RequireClientCert = isTruthyEnv(getenv(pfx+"TCPS_REQUIRE_CLIENT_CERT")) || isTruthyEnv(getenv("CG_TCPS_CLIENT_AUTH"))
		tgt.TCPS = tcpsCfg
		out = append(out, tgt)
	}
	return out
}

func loadTCPSConfig(getenv func(string) string, pfx, slot string, base *models.PluginSettings) (integrationTCPSConfig, error) {
	tcpsPfx := pfx + "TCPS_"
	rawDSN := strings.TrimSpace(getenv(tcpsPfx + "DSN"))
	host := strings.TrimSpace(getenv(tcpsPfx + "HOST"))
	portStr := strings.TrimSpace(getenv(tcpsPfx + "PORT"))
	service := firstNonEmptyEnv(getenv, tcpsPfx+"SERVICE_NAME", tcpsPfx+"SERVICE")
	sid := strings.TrimSpace(getenv(tcpsPfx + "SID"))
	tns := firstNonEmptyEnv(getenv, tcpsPfx+"TNS_DESCRIPTOR", tcpsPfx+"TNS")
	walletPath := strings.TrimSpace(getenv(tcpsPfx + "WALLET_PATH"))
	walletPass := getenv(tcpsPfx + "WALLET_PASSWORD")
	caCert, err := readPEMFromEnvOrFile(getenv(tcpsPfx+"CA_CERT"), getenv(tcpsPfx+"CA_FILE"))
	if err != nil {
		return integrationTCPSConfig{}, err
	}
	clientCert, err := readPEMFromEnvOrFile(getenv(tcpsPfx+"CLIENT_CERT"), getenv(tcpsPfx+"CLIENT_CERT_FILE"))
	if err != nil {
		return integrationTCPSConfig{}, err
	}
	clientKey, err := readPEMFromEnvOrFile(getenv(tcpsPfx+"CLIENT_KEY"), getenv(tcpsPfx+"CLIENT_KEY_FILE"))
	if err != nil {
		return integrationTCPSConfig{}, err
	}

	// Shared TCPS belongs to one slot; unscoped shared configuration defaults to 26ai.
	rawGlobalSlot := strings.TrimSpace(getenv("CG_IT_TCPS_VERSION"))
	globalSlot := normalizeTCPSVersionSlot(rawGlobalSlot)
	if globalSlot == "" {
		return integrationTCPSConfig{}, fmt.Errorf("unknown CG_IT_TCPS_VERSION %q", rawGlobalSlot)
	}
	if rawDSN == "" && portStr == "" && host == "" && tns == "" && globalSlot == slot {
		rawDSN = strings.TrimSpace(getenv("CG_IT_TCPS_DSN"))
		host = strings.TrimSpace(getenv("CG_IT_TCPS_HOST"))
		portStr = strings.TrimSpace(getenv("CG_IT_TCPS_PORT"))
		service = firstNonEmptyEnv(getenv, "CG_IT_TCPS_SERVICE_NAME", "CG_IT_TCPS_SERVICE")
		sid = strings.TrimSpace(getenv("CG_IT_TCPS_SID"))
		tns = firstNonEmptyEnv(getenv, "CG_IT_TCPS_TNS_DESCRIPTOR", "CG_IT_TCPS_TNS")
		if walletPath == "" {
			walletPath = strings.TrimSpace(getenv("CG_IT_TCPS_WALLET_PATH"))
			walletPass = getenv("CG_IT_TCPS_WALLET_PASSWORD")
		}
		if caCert == "" {
			caCert, err = readPEMFromEnvOrFile(getenv("CG_IT_TCPS_CA_CERT"), getenv("CG_IT_TCPS_CA_FILE"))
			if err != nil {
				return integrationTCPSConfig{}, err
			}
		}
		if clientCert == "" {
			clientCert, err = readPEMFromEnvOrFile(getenv("CG_IT_TCPS_CLIENT_CERT"), getenv("CG_IT_TCPS_CLIENT_CERT_FILE"))
			if err != nil {
				return integrationTCPSConfig{}, err
			}
		}
		if clientKey == "" {
			clientKey, err = readPEMFromEnvOrFile(getenv("CG_IT_TCPS_CLIENT_KEY"), getenv("CG_IT_TCPS_CLIENT_KEY_FILE"))
			if err != nil {
				return integrationTCPSConfig{}, err
			}
		}
	}

	if rawDSN == "" && host == "" && portStr == "" && tns == "" && caCert == "" && walletPath == "" {
		if base != nil && base.TLSMode != "disable" {
			return integrationTCPSConfig{
				Configured:     true,
				Host:           base.Host,
				Port:           base.Port,
				ConnectionType: base.ConnectionType,
				ServiceName:    base.ServiceName,
				SID:            base.SID,
				TNSDescriptor:  base.TNSDescriptor,
				WalletPath:     base.WalletPath,
				WalletPassword: base.Secrets.WalletPassword,
				CACert:         base.Secrets.TLSCACert,
				ClientCert:     base.Secrets.TLSClientCert,
				ClientKey:      base.Secrets.TLSClientKey,
			}, nil
		}
		return integrationTCPSConfig{}, nil
	}

	if rawDSN != "" {
		s, pErr := parseDSNToSettings(rawDSN)
		if pErr != nil {
			return integrationTCPSConfig{}, pErr
		}
		return integrationTCPSConfig{
			Configured:     true,
			RawDSN:         rawDSN,
			Host:           s.Host,
			Port:           s.Port,
			ConnectionType: s.ConnectionType,
			ServiceName:    s.ServiceName,
			SID:            s.SID,
			TNSDescriptor:  s.TNSDescriptor,
			WalletPath:     firstNonEmptyStr(walletPath, s.WalletPath),
			WalletPassword: firstNonEmptyStr(walletPass, s.Secrets.WalletPassword),
			CACert:         caCert,
			ClientCert:     clientCert,
			ClientKey:      clientKey,
		}, nil
	}

	port := 2484
	if portStr != "" {
		parsed, pErr := strconv.Atoi(portStr)
		if pErr != nil || parsed < 1 || parsed > 65535 {
			return integrationTCPSConfig{}, fmt.Errorf("invalid TCPS port")
		}
		port = parsed
	}
	connType := base.ConnectionType
	if tns != "" {
		connType = "tns"
	} else if sid != "" && service == "" {
		connType = "sid"
	} else if service != "" {
		connType = "serviceName"
	}
	return integrationTCPSConfig{
		Configured:     true,
		Host:           firstNonEmptyStr(host, base.Host),
		Port:           port,
		ConnectionType: connType,
		ServiceName:    firstNonEmptyStr(service, base.ServiceName),
		SID:            firstNonEmptyStr(sid, base.SID),
		TNSDescriptor:  firstNonEmptyStr(tns, base.TNSDescriptor),
		WalletPath:     walletPath,
		WalletPassword: walletPass,
		CACert:         caCert,
		ClientCert:     clientCert,
		ClientKey:      clientKey,
	}, nil
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func normalizeTCPSVersionSlot(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" || v == "23ai" {
		return "26ai"
	}
	if slices.Contains([]string{"11g", "19c", "21c", "26ai"}, v) {
		return v
	}
	return ""
}

func parseOracleMajor(ver string) (int, error) {
	head := strings.TrimSpace(strings.Split(ver, ".")[0])
	n, err := strconv.Atoi(head)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid Oracle major version %q", ver)
	}
	return n, nil
}

func matchesOracleSlot(slot string, major int) bool {
	switch slot {
	case "11g":
		return major == 11
	case "19c":
		return major == 19
	case "21c":
		return major == 21
	case "26ai", "23ai":
		// Oracle 23ai/26ai Free reports release 23.x (e.g. 23.5, 23.26) or 26.x.
		return major >= 23
	default:
		return false
	}
}

func withMaxJSONBytes(rawDSN string, budget int) string {
	u, err := url.Parse(rawDSN)
	if err != nil {
		return rawDSN
	}
	q := u.Query()
	q.Set("MAX JSON BYTES", strconv.Itoa(budget))
	u.RawQuery = q.Encode()
	return u.String()
}

func clonePluginSettings(s *models.PluginSettings) *models.PluginSettings {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

func redactSensitiveText(msg string, s *models.PluginSettings, rawDSNs ...string) string {
	out := msg
	for _, dsn := range rawDSNs {
		if strings.TrimSpace(dsn) != "" {
			out = strings.ReplaceAll(out, dsn, "[REDACTED_DSN]")
		}
		if u, err := url.Parse(dsn); err == nil {
			secrets := []string{u.Query().Get("WALLET PASSWORD")}
			if u.User != nil {
				pass, _ := u.User.Password()
				secrets = append(secrets, pass)
			}
			for _, secret := range secrets {
				if secret != "" {
					userInfoForm := strings.TrimPrefix(url.UserPassword("u", secret).String(), "u:")
					for _, encoded := range []string{userInfoForm, url.QueryEscape(secret), url.PathEscape(secret), secret} {
						out = strings.ReplaceAll(out, encoded, "[REDACTED]")
					}
				}
			}
		}
	}
	if s != nil {
		for _, secret := range []string{s.Secrets.Password, s.Secrets.WalletPassword, s.Secrets.TLSClientKey} {
			if secret != "" {
				userInfoForm := strings.TrimPrefix(url.UserPassword("u", secret).String(), "u:")
				for _, encoded := range []string{userInfoForm, url.QueryEscape(secret), url.PathEscape(secret), secret} {
					out = strings.ReplaceAll(out, encoded, "[REDACTED]")
				}
			}
		}
	}
	return out
}

func generateWrongCAPEM() (string, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "CrimsonGate Ephemeral Wrong CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}

func TestIntegrationEnvMatrix(t *testing.T) {
	empty := loadIntegrationTargets(func(string) string { return "" })
	if len(empty) != 4 {
		t.Fatalf("expected 4 matrix slots, got %d", len(empty))
	}
	for _, tgt := range empty {
		if tgt.Configured || tgt.Required {
			t.Fatalf("slot %s unexpectedly configured/required with empty env", tgt.Slot)
		}
	}

	wrongCA, err := generateWrongCAPEM()
	if err != nil || !strings.Contains(wrongCA, "BEGIN CERTIFICATE") {
		t.Fatalf("generateWrongCAPEM failed: %v", err)
	}

	env := map[string]string{
		"CG_IT_PASSWORD":          "SharedSecret#123",
		"CG_IT_REQUIRED":          "11g,26ai",
		"CG_IT_11G_HOST":          "127.0.0.1",
		"CG_IT_11G_PORT":          "1521",
		"CG_IT_11G_SID":           "XE",
		"CG_IT_19C_DSN":           "oracle://GRAFANA_RO:Pass%4019c%231@127.0.0.1:1522/ORCLPDB1",
		"CG_IT_21C_ENABLED":       "false",
		"CG_IT_21C_HOST":          "127.0.0.1",
		"CG_IT_23AI_PORT":         "1524",
		"CG_IT_23AI_TCPS_PORT":    "2484",
		"CG_IT_23AI_TCPS_CA_CERT": wrongCA,
	}
	targets := loadIntegrationTargets(func(k string) string { return env[k] })

	bySlot := map[string]integrationTarget{}
	for _, tgt := range targets {
		bySlot[tgt.Slot] = tgt
	}

	t11 := bySlot["11g"]
	if !t11.Configured || !t11.Required || t11.ConfigErr != nil {
		t.Fatalf("11g unexpected state: configured=%v required=%v err=%v", t11.Configured, t11.Required, t11.ConfigErr)
	}
	if t11.Settings.ConnectionType != "sid" || t11.Settings.SID != "XE" || t11.Settings.User != "GRAFANA_RO" {
		t.Fatalf("11g unexpected settings: type=%s sid=%s user=%s", t11.Settings.ConnectionType, t11.Settings.SID, t11.Settings.User)
	}

	t19 := bySlot["19c"]
	if !t19.Configured || t19.Required || t19.ConfigErr != nil {
		t.Fatalf("19c unexpected state: configured=%v required=%v err=%v", t19.Configured, t19.Required, t19.ConfigErr)
	}
	if t19.Settings.Port != 1522 || t19.Settings.ServiceName != "ORCLPDB1" || t19.Settings.Secrets.Password != "Pass@19c#1" {
		t.Fatalf("19c DSN parse mismatch")
	}

	t21 := bySlot["21c"]
	if t21.Configured {
		t.Fatalf("21c should be disabled when CG_IT_21C_ENABLED=false")
	}

	t26 := bySlot["26ai"]
	if !t26.Configured || !t26.Required || t26.ConfigErr != nil {
		t.Fatalf("26ai alias fallback failed: configured=%v required=%v err=%v", t26.Configured, t26.Required, t26.ConfigErr)
	}
	if t26.Settings.ServiceName != "FREEPDB1" || t26.Settings.Port != 1524 {
		t.Fatalf("26ai unexpected service=%s port=%d", t26.Settings.ServiceName, t26.Settings.Port)
	}
	if !t26.TCPS.Configured || t26.TCPS.Port != 2484 || t26.TCPS.CACert == "" {
		t.Fatalf("26ai TCPS config not loaded")
	}

	// Verify connector accepts generated ephemeral CA for negative TCPS validation.
	tcpsSettings := clonePluginSettings(t26.Settings)
	tcpsSettings.TLSMode = "tcps"
	tcpsSettings.Port = t26.TCPS.Port
	tcpsSettings.Secrets.TLSCACert = wrongCA
	if _, err := connector(tcpsSettings); err != nil {
		t.Fatalf("connector rejected valid ephemeral CA PEM: %v", err)
	}

	// Verify .env files are strictly rejected.
	if _, err := readPEMFromEnvOrFile("", "/tmp/.env"); err == nil {
		t.Fatal("expected .env path rejection")
	}
	if _, err := readPEMFromEnvOrFile("", "/tmp/.env.local"); err == nil {
		t.Fatal("expected .env.local path rejection")
	}

	// Verify redaction never leaks DSNs or passwords.
	redacted := redactSensitiveText("failed on "+t19.RawDSN+" pw="+t19.Settings.Secrets.Password, t19.Settings, t19.RawDSN)
	if strings.Contains(redacted, "Pass@19c#1") || strings.Contains(redacted, "oracle://") {
		t.Fatal("sensitive text was not redacted")
	}

	// Verify slot matching and version parsing.
	if m, err := parseOracleMajor("23.5.0.24.07"); err != nil || !matchesOracleSlot("26ai", m) || matchesOracleSlot("19c", m) {
		t.Fatalf("23.5 slot match failed: major=%d err=%v", m, err)
	}
	if m, err := parseOracleMajor("11.2.0.2.0"); err != nil || !matchesOracleSlot("11g", m) {
		t.Fatalf("11.2 slot match failed: major=%d err=%v", m, err)
	}
	if got := withMaxJSONBytes("oracle://u:p@127.0.0.1:1521/FREEPDB1", 1025); !strings.Contains(got, "MAX+JSON+BYTES=1025") {
		t.Fatalf("withMaxJSONBytes failed")
	}
}

// validateIntegrationTargets runs before the no-target skip, so required CI lanes fail closed.
func validateIntegrationTargets(targets []integrationTarget) error {
	for _, tgt := range targets {
		if tgt.ConfigErr != nil {
			return fmt.Errorf("invalid %s configuration: %w", tgt.Slot, tgt.ConfigErr)
		}
		if tgt.Required && !tgt.Configured {
			return fmt.Errorf("required Oracle slot %s is not configured", tgt.Slot)
		}
	}
	return nil
}

func TestIntegrationEnvRequiredValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"requireAllEmpty", map[string]string{"CG_IT_REQUIRE_ALL": "1"}},
		{"unknownSlot", map[string]string{"CG_IT_REQUIRED": "19"}},
		{"missingRequired", map[string]string{"CG_IT_REQUIRED": "19c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if validateIntegrationTargets(loadIntegrationTargets(func(k string) string { return tc.env[k] })) == nil {
				t.Fatal("expected invalid required configuration to fail")
			}
		})
	}
}

func TestIntegrationEnvSharedTCPSAndRedaction(t *testing.T) {
	env := map[string]string{"CG_IT_TCPS_PORT": "2484"}
	base := &models.PluginSettings{Host: "localhost", Port: 1521, TLSMode: "disable"}
	for _, slot := range []string{"11g", "19c", "21c", "26ai"} {
		cfg, err := loadTCPSConfig(func(k string) string { return env[k] }, "CG_IT_"+strings.ToUpper(slot)+"_", slot, base)
		if err != nil || cfg.Configured != (slot == "26ai") {
			t.Fatalf("shared TCPS scope %s: configured=%v err=%v", slot, cfg.Configured, err)
		}
	}
	secret := "pass word+/@:#?"
	settings := &models.PluginSettings{Secrets: models.SecretPluginSettings{Password: secret}}
	for _, encoded := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
		if got := redactSensitiveText("error: "+encoded, settings); got != "error: [REDACTED]" {
			t.Fatal("encoded secret was not fully redacted")
		}
	}
	for _, slot := range []string{"11g", "19c", "21c"} {
		if matchesOracleSlot(slot, 23) {
			t.Fatalf("wrong version accepted for %s", slot)
		}
	}
}

func TestIntegrationEnvVersionOverrideIsExplicit(t *testing.T) {
	env := map[string]string{"CG_IT_19C_HOST": "localhost", "CG_IT_PASSWORD": "dummy", "CG_IT_19C_SKIP_VERSION_CHECK": "1"}
	targets := loadIntegrationTargets(func(k string) string { return env[k] })
	if !targets[1].SkipVersionCheck {
		t.Fatal("explicit version override not loaded")
	}
	delete(env, "CG_IT_19C_SKIP_VERSION_CHECK")
	if loadIntegrationTargets(func(k string) string { return env[k] })[1].SkipVersionCheck {
		t.Fatal("version check bypassed without explicit override")
	}
	raw := "oracle://" + url.UserPassword("u", "pass word+/#?").String() + "@localhost:1521/s"
	for _, secret := range []string{"pass word+/#?", url.QueryEscape("pass word+/#?"), url.PathEscape("pass word+/#?")} {
		if got := redactSensitiveText("failure "+secret, nil, raw); got != "failure [REDACTED]" {
			t.Fatal("DSN secret fragment not redacted")
		}
	}
}
