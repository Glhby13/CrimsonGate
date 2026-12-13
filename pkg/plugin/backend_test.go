package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/configurations"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestMacros(t *testing.T) {
	q := backend.DataQuery{Interval: time.Minute, TimeRange: backend.TimeRange{From: time.Unix(100, 0), To: time.Unix(200, 0)}}
	for _, m := range []string{"timeFilter(ts)", "timeFrom()", "timeTo()", "timeGroup(ts,'5m',NULL)", "timeGroupAlias(COALESCE(ts,ts2),'1h',previous)", "unixEpochFilter(ts)", "unixEpochFrom()", "unixEpochTo()", "unixEpochNanoFilter(ts)", "unixEpochNanoFrom()", "unixEpochNanoTo()", "unixEpochGroup(ts,'5m')", "unixEpochGroupAlias(ts,'5m',0)", "timeGroup(ts,$__interval,NULL)"} {
		s, _, e := expandMacros("SELECT $__"+m+";", q)
		if e != nil || strings.Contains(s, "$__") || strings.HasSuffix(s, ";") {
			t.Errorf("%s: %s %v", m, s, e)
		}
	}
	for _, m := range []string{"timeGroup(ts,'1m);DROP TABLE x--')", "timeGroup(ts,'0s')", "timeGroup(ts,'1h',NaN)", "timeFilter()", "timeFrom(1)", "bogus()", "timeGroup(ts,'1h',1 OR 1=1)"} {
		if _, _, e := expandMacros("$__"+m, q); e == nil {
			t.Errorf("accepted %s", m)
		}
	}
	s, _, e := expandMacros("SELECT '$__timeFrom()', \"$__timeTo()\" -- $__bad()\n/* $__bad() */ $__interval_ms", q)
	if e != nil || !strings.Contains(s, "60000") {
		t.Fatal(s, e)
	}
	s, fill, e := expandMacros("$__timeGroupAlias(ts,'5m',previous)", q)
	if e != nil || !strings.Contains(s, "NUMTODSINTERVAL") || fill.Mode != data.FillModePrevious {
		t.Fatal(s, fill, e)
	}
}
func TestConversions(t *testing.T) {
	cases := []struct {
		typ   string
		p, s  int64
		value any
		want  data.FieldType
	}{{"NUMBER", 10, 0, int64(42), data.FieldTypeNullableInt64}, {"NUMBER", 18, 3, 1.25, data.FieldTypeNullableFloat64}, {"NUMBER", 38, 0, "123", data.FieldTypeNullableFloat64}, {"BINARY_DOUBLE", 0, 0, 1.1, data.FieldTypeNullableFloat64}, {"DATE", 0, 0, time.Now(), data.FieldTypeNullableTime}, {"TimeStampTZ_DTY", 0, 0, goora.TimeStampTZ(time.Now()), data.FieldTypeNullableTime}, {"VARCHAR2", 0, 0, "text", data.FieldTypeNullableString}, {"CLOB", 0, 0, goora.Clob{String: "text", Valid: true}, data.FieldTypeNullableString}, {"RAW", 0, 0, []byte{1, 2}, data.FieldTypeNullableString}, {"BOOLEAN", 0, 0, true, data.FieldTypeNullableBool}, {"INTERVALYM", 0, 0, "+01-02", data.FieldTypeNullableString}, {"JSON", 0, 0, `{"x":1}`, data.FieldTypeNullableString}}
	for _, c := range cases {
		f := fieldFor("x", c.typ, c.p, c.s, true)
		if f.Type() != c.want {
			t.Fatalf("%s: %v", c.typ, f.Type())
		}
		if e := appendValue(f, c.value); e != nil {
			t.Fatal(c.typ, e)
		}
		if e := appendValue(f, nil); e != nil {
			t.Fatal(e)
		}
		if f.Len() != 2 || !f.NilAt(1) {
			t.Fatal("null not preserved")
		}
	}
	if len(textValue(strings.Repeat("x", maxCellBytes+20))) > maxCellBytes+30 {
		t.Fatal("not capped")
	}
	if textValue([]byte{1, 255}) != "hex:01ff" {
		t.Fatal("binary")
	}
}
func TestFrameLimitAndTimeSeries(t *testing.T) {
	db, m, e := sqlmock.New()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	now := time.Now().UTC()
	m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRowsWithColumnDefinition(sqlmock.NewColumn("time").OfType("TIMESTAMP", now), sqlmock.NewColumn("host").OfType("VARCHAR2", ""), sqlmock.NewColumn("cpu").OfType("NUMBER", float64(0)).WithPrecisionAndScale(10, 2)).AddRow(now, "a", 1.0).AddRow(now, "b", 2.0).AddRow(now.Add(time.Minute), "a", 3.0))
	d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2, MaxRows: 2}}
	r := d.query(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(`{"rawSql":"SELECT metrics","format":"time_series"}`)})
	if r.Error != nil {
		t.Fatal(r.Error)
	}
	if len(r.Frames) != 1 || r.Frames[0].Meta == nil || len(r.Frames[0].Meta.Notices) != 1 {
		t.Fatal("missing truncation notice")
	}
	if e = m.ExpectationsWereMet(); e != nil {
		t.Fatal(e)
	}
}
func TestHealthFallback(t *testing.T) {
	db, m, _ := sqlmock.New()
	defer func() { _ = db.Close() }()
	m.ExpectQuery("SELECT banner").WillReturnError(errors.New("ORA-00942"))
	m.ExpectQuery("SELECT \\* FROM PRODUCT_COMPONENT_VERSION").WillReturnRows(sqlmock.NewRows([]string{"PRODUCT", "VERSION"}).AddRow("Oracle Database", "11.2.0.4.0"))
	d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 1}}
	r, e := d.CheckHealth(context.Background(), nil)
	if e != nil || r.Status != backend.HealthStatusOk || r.Message != "Connected. Oracle 11.2.0.4.0" {
		t.Fatal(r, e)
	}
}
func TestResourceBinds(t *testing.T) {
	db, m, _ := sqlmock.New()
	defer func() { _ = db.Close() }()
	attack := "X' OR 1=1 --"
	m.ExpectQuery("SELECT table_name").WithArgs(attack, attack).WillReturnRows(sqlmock.NewRows([]string{"TABLE_NAME"}).AddRow("T"))
	d := Datasource{db: db, settings: &models.PluginSettings{MaxRows: 10, QueryTimeoutSeconds: 1}}
	e := d.CallResource(context.Background(), &backend.CallResourceRequest{Method: "GET", Path: "tables", URL: "http://plugin/tables?schema=X%27+OR+1%3D1+--"}, backend.CallResourceResponseSenderFunc(func(r *backend.CallResourceResponse) error {
		if r.Status != 200 || string(r.Body) != `["T"]` {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		return nil
	}))
	if e != nil {
		t.Fatal(e)
	}
	if e = m.ExpectationsWereMet(); e != nil {
		t.Fatal(e)
	}
}
func TestSecretErrors(t *testing.T) {
	for _, msg := range []string{"oracle://user:secret@host", "password=secret", "ORA-01017 secret", "tls: secret"} {
		if strings.Contains(safeError(errors.New(msg)), "secret") {
			t.Fatal("secret leaked")
		}
	}
}

func TestFillTimeGrid(t *testing.T) {
	start := time.Unix(0, 0).UTC()
	end := start.Add(2 * time.Minute)
	a, b := 1.0, 3.0
	for _, mode := range []data.FillMode{data.FillModeNull, data.FillModePrevious, data.FillModeValue} {
		f := data.NewFrame("A", data.NewField("time", nil, []*time.Time{&start, &end}), data.NewField("cpu", nil, []*float64{&a, &b}))
		out, e := fillTimeGrid(f, time.Minute, &data.FillMissing{Mode: mode, Value: 7}, 10)
		if e != nil || out.Rows() != 3 {
			t.Fatal(out, e)
		}
		v := out.Fields[1].At(1).(*float64)
		if mode == data.FillModeNull && v != nil {
			t.Fatal("expected null")
		}
		if mode == data.FillModePrevious && (v == nil || *v != 1) {
			t.Fatal("previous")
		}
		if mode == data.FillModeValue && (v == nil || *v != 7) {
			t.Fatal("value")
		}
	}
	f := data.NewFrame("A", data.NewField("time", nil, []*time.Time{&start, &end}), data.NewField("cpu", nil, []*float64{&a, &b}))
	if _, e := fillTimeGrid(f, time.Nanosecond, &data.FillMissing{}, 10); e == nil {
		t.Fatal("unbounded expansion")
	}
}
func TestConnectorModes(t *testing.T) {
	for _, mode := range []string{"serviceName", "sid", "tns"} {
		s := &models.PluginSettings{Host: "localhost", Port: 1521, ConnectionType: mode, ServiceName: "FREEPDB1", SID: "ORCL", User: "test", TLSMode: "disable", QueryTimeoutSeconds: 2, TNSDescriptor: "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=localhost)(PORT=1521))(CONNECT_DATA=(SERVICE_NAME=FREEPDB1)))", Secrets: models.SecretPluginSettings{Password: "p@ss/?#"}}
		c, e := connector(s)
		if e != nil {
			t.Fatal(e)
		}
		wrapped := c.(*sessionConnector)
		if _, e := configurations.ParseConfig(wrapped.dsn); e != nil {
			t.Fatal("invalid driver configuration", mode)
		}
		u, e := url.Parse(wrapped.dsn)
		if e != nil {
			t.Fatal(e)
		}
		password, _ := u.User.Password()
		if password != s.Secrets.Password {
			t.Fatal("password escaping")
		}
		if mode == "tns" && u.Query().Get("connStr") != s.TNSDescriptor {
			t.Fatal("descriptor escaping")
		}
	}
}

func TestConnectorLongPassword(t *testing.T) {
	for _, length := range []int{30, 31, 38, 63} {
		pw := strings.Repeat("A", length)
		s := &models.PluginSettings{Host: "localhost", Port: 1521, ConnectionType: "serviceName", ServiceName: "FREEPDB1", User: "test", TLSMode: "disable", QueryTimeoutSeconds: 2, Secrets: models.SecretPluginSettings{Password: pw}}
		c, e := connector(s)
		if e != nil {
			t.Fatalf("len=%d: %v", length, e)
		}
		wrapped := c.(*sessionConnector)
		cfg, e := configurations.ParseConfig(wrapped.dsn)
		if e != nil {
			t.Fatalf("len=%d: ParseConfig failed", length)
		}
		if cfg.Password != pw {
			t.Fatalf("len=%d: password length mismatch got=%d", length, len(cfg.Password))
		}
		if cfg.MaxJsonBytes != int64(maxCellBytes+1) {
			t.Fatalf("len=%d: MaxJsonBytes=%d, want %d", length, cfg.MaxJsonBytes, maxCellBytes+1)
		}
	}
}

func TestJSONDecoding(t *testing.T) {
	db, m, e := sqlmock.New()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	jsonBytes := []byte(`{"language":"id","message":"Selamat pagi"}`)
	osonBytes := []byte{0xff, 'J', 'Z', 0x01}
	rawBytes := []byte{0x00, 0x01, 0xfe, 0xff}
	rows := sqlmock.NewRowsWithColumnDefinition(
		sqlmock.NewColumn("json_val").OfType("JSON", []byte{}),
		sqlmock.NewColumn("blob_val").OfType("LongRaw", []byte{}),
	).AddRow(jsonBytes, rawBytes).AddRow(nil, nil).AddRow(osonBytes, rawBytes)
	m.ExpectQuery("SELECT").WillReturnRows(rows)
	d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2, MaxRows: 100}}
	r := d.query(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(`{"rawSql":"SELECT json_val, blob_val FROM t","format":"table"}`)})
	if r.Error != nil {
		t.Fatal(r.Error)
	}
	if len(r.Frames) != 1 || r.Frames[0].Rows() != 3 {
		t.Fatalf("unexpected frame rows: %d", len(r.Frames))
	}
	jf := r.Frames[0].Fields[0]
	bf := r.Frames[0].Fields[1]
	if got := *jf.At(0).(*string); got != string(jsonBytes) {
		t.Fatalf("json row 0 = %q, want %q", got, string(jsonBytes))
	}
	if !jf.NilAt(1) {
		t.Fatal("json row 1 expected nil")
	}
	if got := *jf.At(2).(*string); got != "hex:ff4a5a01" {
		t.Fatalf("non-utf8 json fallback = %q", got)
	}
	if got := *bf.At(0).(*string); got != "hex:0001feff" {
		t.Fatalf("blob row 0 = %q, want hex:0001feff", got)
	}
	if got := jsonTextValue(goora.Blob{Data: jsonBytes, Valid: true}); got != string(jsonBytes) {
		t.Fatalf("jsonTextValue(Blob) = %q", got)
	}
	if got := jsonTextValue(goora.Blob{Data: osonBytes, Valid: true}); got != "hex:ff4a5a01" {
		t.Fatalf("jsonTextValue(non-utf8 Blob) = %q", got)
	}
	if e = m.ExpectationsWereMet(); e != nil {
		t.Fatal(e)
	}
}

func TestUTF8RuneBoundaryTruncation(t *testing.T) {
	// 4-byte emoji (🚀 = F0 9F 9A 80) crossing maxCellBytes at every possible offset (1, 2, 3 bytes past boundary).
	const suffix = "…[truncated]"
	for _, leadPad := range []int{maxCellBytes - 3, maxCellBytes - 2, maxCellBytes - 1} {
		s := strings.Repeat("a", leadPad) + "🚀tail"
		got, truncated := truncateString(s, maxCellBytes)
		if !truncated || !strings.HasSuffix(got, suffix) {
			t.Fatalf("leadPad=%d: expected truncation suffix", leadPad)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("leadPad=%d: truncated string is invalid UTF-8", leadPad)
		}
		body := strings.TrimSuffix(got, suffix)
		if len(body) != leadPad {
			t.Fatalf("leadPad=%d: body len=%d, want %d", leadPad, len(body), leadPad)
		}

		// Simulate driver returning maxCellBytes+1 raw bytes that split the 4-byte emoji mid-rune.
		raw := []byte(s)[:maxCellBytes+1]
		jgot, jtrunc := jsonTextValueCapped(raw)
		if !jtrunc || !strings.HasSuffix(jgot, suffix) {
			t.Fatalf("leadPad=%d: expected JSON truncation suffix", leadPad)
		}
		if !utf8.ValidString(jgot) {
			t.Fatalf("leadPad=%d: truncated JSON is invalid UTF-8", leadPad)
		}
		if strings.HasPrefix(jgot, "hex:") {
			t.Fatalf("leadPad=%d: truncated UTF-8 JSON fell back to hex", leadPad)
		}
		if len(strings.TrimSuffix(jgot, suffix)) != leadPad {
			t.Fatalf("leadPad=%d: JSON body len=%d, want %d", leadPad, len(strings.TrimSuffix(jgot, suffix)), leadPad)
		}
	}

	// Verify readFrame emits a truncation notice when a JSON cell exceeds maxCellBytes.
	db, m, e := sqlmock.New()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	oversized := append([]byte(`{"s":"`+strings.Repeat("é", maxCellBytes/2)+`"}`), 'x')
	rows := sqlmock.NewRowsWithColumnDefinition(
		sqlmock.NewColumn("json_val").OfType("JSON", []byte{}),
	).AddRow(oversized[:maxCellBytes+1])
	m.ExpectQuery("SELECT").WillReturnRows(rows)
	d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2, MaxRows: 100}}
	r := d.query(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(`{"rawSql":"SELECT json_val FROM t","format":"table"}`)})
	if r.Error != nil {
		t.Fatal(r.Error)
	}
	if len(r.Frames) != 1 || r.Frames[0].Meta == nil || len(r.Frames[0].Meta.Notices) == 0 {
		t.Fatal("expected cell truncation notice on frame")
	}
	cell := *r.Frames[0].Fields[0].At(0).(*string)
	if !utf8.ValidString(cell) || !strings.HasSuffix(cell, suffix) {
		t.Fatal("expected valid UTF-8 truncated JSON cell")
	}
	if e = m.ExpectationsWereMet(); e != nil {
		t.Fatal(e)
	}
}

func TestQueryModelFormat(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	cases := []struct {
		name           string
		rawJSON        string
		wantUnmarshal  queryFormat
		wantUnmarshalE bool
		wantErr        string
		wantTimeSeries bool
	}{
		{
			name:          "string table",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":"table"}`,
			wantUnmarshal: queryFormatTable,
		},
		{
			name:           "string time_series",
			rawJSON:        `{"rawSql":"SELECT time, cpu FROM t","format":"time_series"}`,
			wantUnmarshal:  queryFormatTimeSeries,
			wantTimeSeries: true,
		},
		{
			name:          "empty string defaults to table",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":""}`,
			wantUnmarshal: "",
		},
		{
			name:          "omitted format defaults to table",
			rawJSON:       `{"rawSql":"SELECT v FROM t"}`,
			wantUnmarshal: "",
		},
		{
			name:          "null format defaults to table",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":null}`,
			wantUnmarshal: "",
		},
		{
			name:           "numeric 0 maps to time_series (QueryFormat.Timeseries)",
			rawJSON:        `{"rawSql":"SELECT time, cpu FROM t","format":0}`,
			wantUnmarshal:  queryFormatTimeSeries,
			wantTimeSeries: true,
		},
		{
			name:          "numeric 1 maps to table (QueryFormat.Table)",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":1}`,
			wantUnmarshal: queryFormatTable,
		},
		{
			name:          "unknown numeric 2 (QueryFormat.Logs) rejected",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":2}`,
			wantUnmarshal: "2",
			wantErr:       "format must be table or time_series",
		},
		{
			name:          "negative numeric rejected",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":-1}`,
			wantUnmarshal: "-1",
			wantErr:       "format must be table or time_series",
		},
		{
			name:          "fractional numeric rejected",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":1.5}`,
			wantUnmarshal: "1.5",
			wantErr:       "format must be table or time_series",
		},
		{
			name:          "unknown string rejected",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":"logs"}`,
			wantUnmarshal: "logs",
			wantErr:       "format must be table or time_series",
		},
		{
			name:          "quoted digit string rejected",
			rawJSON:       `{"rawSql":"SELECT v FROM t","format":"0"}`,
			wantUnmarshal: "0",
			wantErr:       "format must be table or time_series",
		},
		{
			name:           "boolean format fails JSON unmarshal",
			rawJSON:        `{"rawSql":"SELECT v FROM t","format":true}`,
			wantUnmarshalE: true,
			wantErr:        "invalid query JSON",
		},
		{
			name:           "object format fails JSON unmarshal",
			rawJSON:        `{"rawSql":"SELECT v FROM t","format":{}}`,
			wantUnmarshalE: true,
			wantErr:        "invalid query JSON",
		},
		{
			name:           "array format fails JSON unmarshal",
			rawJSON:        `{"rawSql":"SELECT v FROM t","format":[]}`,
			wantUnmarshalE: true,
			wantErr:        "invalid query JSON",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var model queryModel
			err := json.Unmarshal([]byte(tc.rawJSON), &model)
			if tc.wantUnmarshalE {
				if err == nil {
					t.Fatalf("expected unmarshal error, got format=%q", model.Format)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected unmarshal error: %v", err)
				}
				if model.Format != tc.wantUnmarshal {
					t.Fatalf("format=%q, want %q", model.Format, tc.wantUnmarshal)
				}
			}

			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()

			if tc.wantErr == "" {
				if tc.wantTimeSeries {
					rows := sqlmock.NewRowsWithColumnDefinition(
						sqlmock.NewColumn("time").OfType("TIMESTAMP", now),
						sqlmock.NewColumn("cpu").OfType("NUMBER", float64(0)).WithPrecisionAndScale(10, 2),
					).AddRow(now, 42.5)
					mock.ExpectQuery("SELECT").WillReturnRows(rows)
				} else {
					rows := sqlmock.NewRowsWithColumnDefinition(
						sqlmock.NewColumn("v").OfType("VARCHAR2", ""),
					).AddRow("ok")
					mock.ExpectQuery("SELECT").WillReturnRows(rows)
				}
			}

			d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2, MaxRows: 100}}
			resp := d.query(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(tc.rawJSON)})
			if tc.wantErr != "" {
				if resp.Error == nil {
					t.Fatalf("expected error %q, got nil", tc.wantErr)
				}
				if resp.Status != backend.StatusBadRequest || !strings.Contains(resp.Error.Error(), tc.wantErr) {
					t.Fatalf("got status=%v err=%v, want BadRequest containing %q", resp.Status, resp.Error, tc.wantErr)
				}
			} else {
				if resp.Error != nil {
					t.Fatalf("unexpected error: %v", resp.Error)
				}
				if len(resp.Frames) != 1 {
					t.Fatalf("expected 1 frame, got %d", len(resp.Frames))
				}
				if tc.wantTimeSeries {
					if resp.Frames[0].Meta == nil || resp.Frames[0].Meta.Type != data.FrameTypeTimeSeriesWide {
						t.Fatalf("expected TimeSeriesWide frame meta, got %+v", resp.Frames[0].Meta)
					}
				} else if resp.Frames[0].Meta != nil && resp.Frames[0].Meta.Type == data.FrameTypeTimeSeriesWide {
					t.Fatalf("did not expect TimeSeriesWide for table format")
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMacroQuotedIdentifiers(t *testing.T) {
	q := backend.DataQuery{
		Interval:  5 * time.Minute,
		TimeRange: backend.TimeRange{From: time.Unix(100, 0).UTC(), To: time.Unix(200, 0).UTC()},
	}
	cases := []struct {
		name         string
		sql          string
		wantContains string
	}{
		{
			name:         "plain uppercase identifier",
			sql:          `SELECT * FROM T WHERE $__timeFilter(CREATED_AT)`,
			wantContains: `(CREATED_AT BETWEEN TO_TIMESTAMP_TZ(`,
		},
		{
			name:         "quoted mixed-case identifier",
			sql:          `SELECT * FROM "MixedTable" WHERE $__timeFilter("MixedTs")`,
			wantContains: `("MixedTs" BETWEEN TO_TIMESTAMP_TZ(`,
		},
		{
			name:         "quoted identifier with embedded double quote",
			sql:          `SELECT * FROM T WHERE $__timeFilter("My""Ts")`,
			wantContains: `("My""Ts" BETWEEN TO_TIMESTAMP_TZ(`,
		},
		{
			name:         "quoted identifier with space in timeGroupAlias",
			sql:          `SELECT $__timeGroupAlias("Order Date", '5m') FROM T`,
			wantContains: `CAST("Order Date" AS TIMESTAMP WITH TIME ZONE)`,
		},
		{
			name:         "table-qualified mixed-case identifier",
			sql:          `SELECT * FROM T t WHERE $__unixEpochFilter(t."Epoch,Col")`,
			wantContains: `(t."Epoch,Col" BETWEEN 100 AND 200)`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := expandMacros(tc.sql, q)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(got, tc.wantContains) {
				t.Fatalf("got %q, want substring %q", got, tc.wantContains)
			}
		})
	}
}

func TestEpochTimeColumnRangeIsValidated(t *testing.T) {
	run := func(v float64) backend.DataResponse {
		db, m, e := sqlmock.New()
		if e != nil {
			t.Fatal(e)
		}
		defer func() { _ = db.Close() }()
		m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRowsWithColumnDefinition(
			sqlmock.NewColumn("time").OfType("NUMBER", float64(0)),
			sqlmock.NewColumn("v").OfType("NUMBER", float64(0)),
		).AddRow(v, 1.0))
		d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 2, MaxRows: 10}}
		return d.query(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(`{"rawSql":"SELECT 1","format":"time_series"}`)})
	}
	if r := run(1700000000); r.Error != nil {
		t.Fatalf("epoch seconds rejected: %v", r.Error)
	}
	// Milliseconds overflow int64 nanoseconds and used to silently become a garbage date.
	r := run(1700000000000)
	if r.Error == nil || !strings.Contains(r.Error.Error(), "out of range") {
		t.Fatalf("epoch milliseconds not rejected: %v", r.Error)
	}
}

func TestInvalidSettingsSurfaceTheReasonInsteadOfAGenericError(t *testing.T) {
	src := backend.DataSourceInstanceSettings{
		JSONData:                []byte(`{"host":"","port":1521,"serviceName":"X","user":"U"}`),
		DecryptedSecureJSONData: map[string]string{"password": "p"},
	}
	inst, err := NewDatasource(context.Background(), src)
	if err != nil {
		t.Fatalf("NewDatasource must not fail (Grafana would hide the reason): %v", err)
	}
	d := inst.(*Datasource)
	resp, err := d.QueryData(context.Background(), &backend.QueryDataRequest{Queries: []backend.DataQuery{{RefID: "A", JSON: []byte(`{"rawSql":"SELECT 1 FROM dual"}`)}}})
	if err != nil || resp.Responses["A"].Error == nil || !strings.Contains(resp.Responses["A"].Error.Error(), "invalid host") {
		t.Fatalf("query error = %v (err %v), want 'invalid host'", resp.Responses["A"].Error, err)
	}
	h, _ := d.CheckHealth(context.Background(), nil)
	if h.Status != backend.HealthStatusError || !strings.Contains(h.Message, "invalid host") {
		t.Fatalf("health = %+v", h)
	}
	d.Dispose() // must not panic without a db
}

func TestTLSHandshakeAgainstPlainListenerGetsAHint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			_ = c.Close() // a plain-text listener drops the TLS ClientHello
		}
	}()
	s := &models.PluginSettings{
		ConnectionType: "serviceName", Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, ServiceName: "X", User: "U",
		TLSMode: "tcps", QueryTimeoutSeconds: 3, Secrets: models.SecretPluginSettings{Password: "p"},
	}
	c, e := connector(s)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, e = c.Connect(ctx)
	if e == nil || !strings.Contains(safeError(e), "TCPS") {
		t.Fatalf("safeError = %q (err %v), want a TCPS handshake hint", safeError(e), e)
	}
}

func TestQueryDataRunsIndependentQueriesConcurrently(t *testing.T) {
	db, m, e := sqlmock.New()
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	m.MatchExpectationsInOrder(false)
	for i := 0; i < 4; i++ {
		m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"N"}).AddRow(1)).WillDelayFor(150 * time.Millisecond)
	}
	d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 5, MaxRows: 10, MaxOpenConns: 4}}
	var qs []backend.DataQuery
	for _, id := range []string{"A", "B", "C", "D"} {
		qs = append(qs, backend.DataQuery{RefID: id, JSON: []byte(`{"rawSql":"SELECT 1 FROM dual"}`)})
	}
	start := time.Now()
	resp, err := d.QueryData(context.Background(), &backend.QueryDataRequest{Queries: qs})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"A", "B", "C", "D"} {
		if r, ok := resp.Responses[id]; !ok || r.Error != nil || len(r.Frames) != 1 {
			t.Fatalf("response %s = %+v", id, r)
		}
	}
	if elapsed > 450*time.Millisecond {
		t.Fatalf("4 x 150ms queries took %v; expected them to overlap (< ~450ms)", elapsed)
	}
}

func TestConnectorSetupErrorsKeepTheirReason(t *testing.T) {
	cases := map[string]struct{ jsonData, key, value, want string }{
		"missing wallet": {`"tlsMode":"tcps","walletPath":"/nonexistent-wallet"`, "", "", "cannot load the Oracle wallet"},
		"garbage CA":     {`"tlsMode":"tcps"`, "tlsCACert", "not a pem", "invalid tlsCACert PEM"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			secure := map[string]string{"password": "p"}
			if tc.key != "" {
				secure[tc.key] = tc.value
			}
			inst, err := NewDatasource(context.Background(), backend.DataSourceInstanceSettings{
				JSONData:                []byte(`{"host":"db","port":2484,"serviceName":"X","user":"U",` + tc.jsonData + `}`),
				DecryptedSecureJSONData: secure,
			})
			if err != nil {
				t.Fatal(err)
			}
			h, _ := inst.(*Datasource).CheckHealth(context.Background(), nil)
			if h.Status != backend.HealthStatusError || !strings.Contains(h.Message, tc.want) {
				t.Fatalf("health = %+v, want %q", h, tc.want)
			}
		})
	}
}
