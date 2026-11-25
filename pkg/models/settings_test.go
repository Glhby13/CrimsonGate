package models

import (
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"testing"
)

func TestSettings(t *testing.T) {
	s, e := LoadPluginSettings(backend.DataSourceInstanceSettings{JSONData: []byte(`{"host":"localhost","serviceName":"FREEPDB1","user":"test"}`), DecryptedSecureJSONData: map[string]string{"password": "test-only"}})
	if e != nil {
		t.Fatal(e)
	}
	if s.Port != 1521 || s.MaxRows != 100000 || s.QueryTimeoutSeconds != 60 {
		t.Fatal("defaults")
	}
	cases := []func(*PluginSettings){func(s *PluginSettings) { s.SessionTimeZone = "UTC'; DROP USER X--" }, func(s *PluginSettings) { s.Port = 65536 }, func(s *PluginSettings) { s.TLSMode = "insecure" }, func(s *PluginSettings) { s.MaxIdleConns = 11 }, func(s *PluginSettings) { s.Secrets.TLSClientKey = "key" }, func(s *PluginSettings) { s.ConnectionType = "unknown" }}
	for i, f := range cases {
		c := *s
		f(&c)
		if c.Validate() == nil {
			t.Errorf("accepted invalid settings %d", i)
		}
	}
}
