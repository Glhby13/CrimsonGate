package models

import (
	"encoding/json"
	"fmt"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type PluginSettings struct {
	Host                   string               `json:"host"`
	Port                   int                  `json:"port"`
	ConnectionType         string               `json:"connectionType"`
	ServiceName            string               `json:"serviceName"`
	SID                    string               `json:"sid"`
	TNSDescriptor          string               `json:"tnsDescriptor"`
	User                   string               `json:"user"`
	TLSMode                string               `json:"tlsMode"`
	WalletPath             string               `json:"walletPath"`
	MaxOpenConns           int                  `json:"maxOpenConns"`
	MaxIdleConns           int                  `json:"maxIdleConns"`
	ConnMaxLifetimeSeconds int                  `json:"connMaxLifetimeSeconds"`
	QueryTimeoutSeconds    int                  `json:"queryTimeoutSeconds"`
	MaxRows                int                  `json:"maxRows"`
	SessionTimeZone        string               `json:"sessionTimeZone"`
	NaiveTimeZone          string               `json:"naiveTimeZone"`
	ReadOnly               *bool                `json:"readOnly,omitempty"`
	OutputMode             string               `json:"outputMode"`
	FrameNameMode          string               `json:"frameNameMode"`
	CompatTimeRangeMacro   bool                 `json:"compatTimeRangeMacro"`
	Secrets                SecretPluginSettings `json:"-"`
}
type SecretPluginSettings struct{ Password, WalletPassword, TLSCACert, TLSClientCert, TLSClientKey string }

// IsReadOnly returns whether the plugin-side read-only SQL guard is enabled (defaults to true).
func (s *PluginSettings) IsReadOnly() bool {
	if s.ReadOnly == nil {
		return true
	}
	return *s.ReadOnly
}

var fixedOffsetPattern = regexp.MustCompile(`^([+-])(\d{2}):(\d{2})$`)

// ParseTimeZone parses an IANA time zone name (e.g. "Asia/Jakarta", "UTC") or a
// fixed numeric offset ("+07:00", "-05:00"). Empty string returns (nil, nil).
func ParseTimeZone(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil, nil
	}
	if m := fixedOffsetPattern.FindStringSubmatch(tz); m != nil {
		hours, _ := strconv.Atoi(m[2])
		mins, _ := strconv.Atoi(m[3])
		if hours > 14 || mins > 59 {
			return nil, fmt.Errorf("invalid time zone offset")
		}
		offset := hours*3600 + mins*60
		if m[1] == "-" {
			offset = -offset
		}
		return time.FixedZone(tz, offset), nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid time zone")
	}
	return loc, nil
}

func LoadPluginSettings(source backend.DataSourceInstanceSettings) (*PluginSettings, error) {
	s := &PluginSettings{Port: 1521, ConnectionType: "serviceName", TLSMode: "disable", MaxOpenConns: 10, MaxIdleConns: 2, ConnMaxLifetimeSeconds: 14400, QueryTimeoutSeconds: 60, MaxRows: 100000, OutputMode: "typed", FrameNameMode: "refId"}
	if len(source.JSONData) > 0 {
		if err := json.Unmarshal(source.JSONData, s); err != nil {
			return nil, fmt.Errorf("invalid datasource settings JSON")
		}
	}
	if s.OutputMode == "" {
		s.OutputMode = "typed"
	}
	if s.FrameNameMode == "" {
		s.FrameNameMode = "refId"
	}
	m := source.DecryptedSecureJSONData
	s.Secrets = SecretPluginSettings{m["password"], m["walletPassword"], m["tlsCACert"], m["tlsClientCert"], m["tlsClientKey"]}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

var zonePattern = regexp.MustCompile(`^[A-Za-z0-9_+:/.-]+$`)

func (s *PluginSettings) Validate() error {
	if strings.TrimSpace(s.User) == "" {
		return fmt.Errorf("user is required")
	}
	if s.Secrets.Password == "" {
		return fmt.Errorf("password is required")
	}
	if s.Port < 1 || s.Port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	switch s.ConnectionType {
	case "serviceName":
		if s.ServiceName == "" {
			return fmt.Errorf("serviceName is required")
		}
	case "sid":
		if s.SID == "" {
			return fmt.Errorf("sid is required")
		}
	case "tns":
		if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(s.TNSDescriptor)), "(DESCRIPTION=") {
			return fmt.Errorf("tnsDescriptor must be a full DESCRIPTION")
		}
	default:
		return fmt.Errorf("invalid connectionType")
	}
	if s.ConnectionType != "tns" && (s.Host == "" || strings.ContainsAny(s.Host, "()/\\?@\r\n")) {
		return fmt.Errorf("invalid host")
	}
	switch s.TLSMode {
	case "disable", "tcps", "tcps-skip-verify":
	default:
		return fmt.Errorf("invalid tlsMode")
	}
	if s.TLSMode == "disable" && (s.WalletPath != "" || s.Secrets.TLSCACert != "" || s.Secrets.TLSClientCert != "" || s.Secrets.TLSClientKey != "") {
		return fmt.Errorf("TLS credentials require tcps")
	}
	if (s.Secrets.TLSClientCert == "") != (s.Secrets.TLSClientKey == "") {
		return fmt.Errorf("tlsClientCert and tlsClientKey must be provided together")
	}
	if s.MaxOpenConns < 1 || s.MaxOpenConns > 1000 || s.MaxIdleConns < 0 || s.MaxIdleConns > s.MaxOpenConns {
		return fmt.Errorf("invalid connection pool limits")
	}
	if s.ConnMaxLifetimeSeconds < 1 || s.ConnMaxLifetimeSeconds > 604800 || s.QueryTimeoutSeconds < 1 || s.QueryTimeoutSeconds > 86400 || s.MaxRows < 1 || s.MaxRows > 1000000 {
		return fmt.Errorf("invalid lifetime, query timeout, or maxRows")
	}
	if s.SessionTimeZone != "" && !zonePattern.MatchString(s.SessionTimeZone) {
		return fmt.Errorf("invalid sessionTimeZone")
	}
	if s.NaiveTimeZone != "" {
		if _, err := ParseTimeZone(s.NaiveTimeZone); err != nil {
			return fmt.Errorf("invalid naiveTimeZone")
		}
	}
	switch s.OutputMode {
	case "", "typed", "string":
	default:
		return fmt.Errorf("invalid outputMode")
	}
	switch s.FrameNameMode {
	case "", "refId", "response":
	default:
		return fmt.Errorf("invalid frameNameMode")
	}
	return nil
}
