package plugin

import (
	"math"
	"testing"
	"time"

	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	goora "github.com/sijms/go-ora/v2"
)

func TestIsFloat64Exact(t *testing.T) {
	exact := []string{
		"0", "-42", "123.45", "9007199254740991", "-9007199254740991",
		"123.4500", "0.5", "3.141592653589793",
		"0.3333333333333333333333333333333333333333",
		"66.66666666666666666666666666666666666667",
		"4.6666666666666666666666666666666666666667",
		"123456789012345.6789",
		// BINARY_FLOAT / BINARY_DOUBLE special values must stay float64.
		"NaN", "Inf", "+Inf", "-Inf", "1E+30", "-1.5e-7",
	}
	for _, s := range exact {
		if !isFloat64Exact(s) {
			t.Errorf("expected isFloat64Exact(%q) = true", s)
		}
	}

	inexact := []string{
		"9007199254740993",
		"-9007199254740993",
		"9223372036854775807",
		"12345678901234567890",
		"12345678901234567890123456789012345678",
	}
	for _, s := range inexact {
		if isFloat64Exact(s) {
			t.Errorf("expected isFloat64Exact(%q) = false", s)
		}
	}
}

func TestSpecialFloatValuesStayFloat64(t *testing.T) {
	f := data.NewField("BF", nil, []*float64{})
	var err error
	for _, v := range []any{float32(3.25), "NaN", "Inf", "-Inf"} {
		f, _, err = appendColumnValueWithOptions(f, v, false, false, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	if f.Type() != data.FieldTypeNullableFloat64 {
		t.Fatalf("column type = %v, want nullable float64 (NaN/Inf must not promote to string)", f.Type())
	}
	if v := f.At(1).(*float64); !math.IsNaN(*v) {
		t.Fatalf("NaN row = %v", *v)
	}
	if v := f.At(2).(*float64); !math.IsInf(*v, 1) {
		t.Fatalf("Inf row = %v", *v)
	}
}

func TestRepeatingDecimalsStayNumeric(t *testing.T) {
	f := data.NewField("RATIO", nil, []*float64{})
	var err error
	f, _, err = appendColumnValueWithOptions(f, "50", false, false, nil)
	if err != nil {
		t.Fatalf("row 0 failed: %v", err)
	}
	f, _, err = appendColumnValueWithOptions(f, "66.66666666666666666666666666666666666667", false, false, nil)
	if err != nil {
		t.Fatalf("row 1 failed: %v", err)
	}
	if f.Type() != data.FieldTypeNullableFloat64 {
		t.Fatalf("expected repeating decimal column to stay NullableFloat64, got %s", f.Type())
	}
}

func TestBigNumberPromotionPreservesPrecision(t *testing.T) {
	f := data.NewField("ID", nil, []*float64{})

	var err error
	f, _, err = appendColumnValueWithOptions(f, int64(42), false, false, nil)
	if err != nil {
		t.Fatalf("row 0 failed: %v", err)
	}
	f, _, err = appendColumnValueWithOptions(f, nil, false, false, nil)
	if err != nil {
		t.Fatalf("row 1 failed: %v", err)
	}
	// Trigger promotion with a 20-digit number (> 2^53).
	f, _, err = appendColumnValueWithOptions(f, "12345678901234567890", false, false, nil)
	if err != nil {
		t.Fatalf("row 2 failed: %v", err)
	}
	if f.Type() != data.FieldTypeNullableString {
		t.Fatalf("expected field promoted to NullableString, got %s", f.Type())
	}
	if f.Len() != 3 {
		t.Fatalf("expected 3 rows, got %d", f.Len())
	}
	if got := *f.At(0).(*string); got != "42" {
		t.Errorf("row 0 = %q, want 42", got)
	}
	if !f.NilAt(1) {
		t.Errorf("row 1 expected nil")
	}
	if got := *f.At(2).(*string); got != "12345678901234567890" {
		t.Errorf("row 2 = %q, want 12345678901234567890", got)
	}
}

func TestStringOutputModeAndNaiveTimeZone(t *testing.T) {
	loc, err := models.ParseTimeZone("+07:00")
	if err != nil {
		t.Fatalf("ParseTimeZone: %v", err)
	}

	// Naive DATE reinterpreted in +07:00.
	tf := data.NewField("DT", nil, []*time.Time{})
	naive := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	tf, _, err = appendColumnValueWithOptions(tf, naive, false, false, loc)
	if err != nil {
		t.Fatalf("typed naive time: %v", err)
	}
	got := *tf.At(0).(*time.Time)
	if got.UTC().Hour() != 3 || got.UTC().Minute() != 30 {
		t.Errorf("expected 03:30 UTC (10:30+07:00), got %v", got.UTC())
	}

	// TIMESTAMP WITH TIME ZONE must NOT be treated as naive.
	if isNaiveTimeType("TIMESTAMP WITH TIME ZONE") {
		t.Errorf("TIMESTAMP WITH TIME ZONE must not be naive")
	}
	if !isNaiveTimeType("DATE") || !isNaiveTimeType("TIMESTAMP(6)") {
		t.Errorf("DATE and TIMESTAMP(6) must be naive")
	}

	// String output mode: nil -> "(null)", timestamp -> RFC3339Nano.
	sf := data.NewField("S", nil, []*string{})
	sf, _, err = appendColumnValueWithOptions(sf, nil, false, true, nil)
	if err != nil {
		t.Fatalf("string nil: %v", err)
	}
	sf, _, err = appendColumnValueWithOptions(sf, goora.TimeStamp(naive), false, true, loc)
	if err != nil {
		t.Fatalf("string ts: %v", err)
	}
	if *sf.At(0).(*string) != "(null)" {
		t.Errorf("nil in string mode = %q, want (null)", *sf.At(0).(*string))
	}
	if *sf.At(1).(*string) != "2026-12-01T10:30:00+07:00" {
		t.Errorf("ts in string mode = %q, want 2026-12-01T10:30:00+07:00", *sf.At(1).(*string))
	}
}

func TestCompatTimeRangeMacroAndEffectiveSQL(t *testing.T) {
	q := backend.DataQuery{
		TimeRange: backend.TimeRange{
			From: time.UnixMilli(1764550800000).UTC(),
			To:   time.UnixMilli(1764572400000).UTC(),
		},
	}
	sqlIn := "SELECT TO_CHAR($__from,'YYYY-MM-DD'), TO_CHAR($__to,'YYYY-MM-DD') FROM dual"

	// Disabled by default -> error (requires parentheses).
	if _, _, err := expandMacros(sqlIn, q); err == nil {
		t.Errorf("expected error for bare $__from when compatTimeRangeMacro is false")
	}

	// Enabled -> expands to TO_TIMESTAMP + NUMTODSINTERVAL.
	got, _, err := expandMacrosWithOptions(sqlIn, q, macroOptions{CompatTimeRangeMacro: true})
	if err != nil {
		t.Fatalf("compat expand failed: %v", err)
	}
	want := "SELECT TO_CHAR(TO_TIMESTAMP('1970-01-01 00:00:00', 'YYYY-MM-DD HH24:MI:SS') + NUMTODSINTERVAL(1764550800000 / 1000, 'SECOND'),'YYYY-MM-DD'), TO_CHAR(TO_TIMESTAMP('1970-01-01 00:00:00', 'YYYY-MM-DD HH24:MI:SS') + NUMTODSINTERVAL(1764572400000 / 1000, 'SECOND'),'YYYY-MM-DD') FROM dual"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	// Effective SQL fallback order: rawSql > o_sql > o_parsed.
	if (queryModel{RawSQL: "SELECT 1", LegacySQL: "SELECT 2"}).effectiveSQL() != "SELECT 1" {
		t.Errorf("rawSql should take precedence")
	}
	if (queryModel{LegacySQL: "SELECT 2", LegacyParsed: "SELECT 3"}).effectiveSQL() != "SELECT 2" {
		t.Errorf("o_sql should be fallback when rawSql is empty")
	}
	if (queryModel{LegacyParsed: "SELECT 3"}).effectiveSQL() != "SELECT 3" {
		t.Errorf("o_parsed should be fallback when rawSql and o_sql are empty")
	}
}

func TestNewPluginSettingsValidation(t *testing.T) {
	base := backend.DataSourceInstanceSettings{
		JSONData:                []byte(`{"host":"db","port":1521,"connectionType":"serviceName","serviceName":"ORCL","user":"ro","naiveTimeZone":"Asia/Jakarta","outputMode":"string","frameNameMode":"response","compatTimeRangeMacro":true}`),
		DecryptedSecureJSONData: map[string]string{"password": "pw"},
	}
	s, err := models.LoadPluginSettings(base)
	if err != nil {
		t.Fatalf("valid settings failed: %v", err)
	}
	if !s.IsReadOnly() {
		t.Errorf("ReadOnly should default to true")
	}
	if s.OutputMode != "string" || s.FrameNameMode != "response" || !s.CompatTimeRangeMacro || s.NaiveTimeZone != "Asia/Jakarta" {
		t.Errorf("unexpected settings parsed: %+v", s)
	}

	bad := []string{
		`{"host":"db","port":1521,"connectionType":"serviceName","serviceName":"ORCL","user":"ro","outputMode":"xml"}`,
		`{"host":"db","port":1521,"connectionType":"serviceName","serviceName":"ORCL","user":"ro","frameNameMode":"other"}`,
		`{"host":"db","port":1521,"connectionType":"serviceName","serviceName":"ORCL","user":"ro","naiveTimeZone":"Mars/Olympus"}`,
	}
	for _, raw := range bad {
		_, err := models.LoadPluginSettings(backend.DataSourceInstanceSettings{
			JSONData:                []byte(raw),
			DecryptedSecureJSONData: map[string]string{"password": "pw"},
		})
		if err == nil {
			t.Errorf("expected validation error for %s", raw)
		}
	}
}
