//go:build integration

package plugin

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func openIntegrationDB(tgt integrationTarget) (*sql.DB, *models.PluginSettings, error) {
	s := clonePluginSettings(tgt.Settings)
	if s == nil {
		var err error
		s, err = parseDSNToSettings(tgt.RawDSN)
		if err != nil {
			return nil, nil, err
		}
	}
	s.MaxOpenConns = 1
	s.MaxIdleConns = 1
	if s.QueryTimeoutSeconds <= 0 {
		s.QueryTimeoutSeconds = 20
	}
	if s.MaxRows <= 0 {
		s.MaxRows = 10000
	}
	c, err := integrationConnector(s, tgt.RawDSN)
	if err != nil {
		return nil, nil, err
	}
	db := sql.OpenDB(c)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, s, nil
}

// integrationConnector exercises the product connector and retains DSN-only driver options.
func integrationConnector(s *models.PluginSettings, rawDSN string) (driver.Connector, error) {
	c, err := connector(s)
	if err != nil || rawDSN == "" {
		return c, err
	}
	sc, ok := c.(*sessionConnector)
	if !ok {
		return nil, fmt.Errorf("unexpected product connector type")
	}
	original, err := url.Parse(rawDSN)
	if err != nil {
		return nil, fmt.Errorf("invalid integration DSN")
	}
	configured, err := url.Parse(sc.dsn)
	if err != nil {
		return nil, err
	}
	q := original.Query()
	for key := range q {
		// Endpoint and TLS options come from the settings under test, so a
		// negative control is never undone by the original DSN.
		upper := strings.ToUpper(key)
		if upper == "CONNSTR" || upper == "SID" || upper == "SERVICE NAME" || upper == "SERVER" || containsAny(upper, "SSL", "WALLET") {
			q.Del(key)
		}
	}
	for key, values := range configured.Query() {
		// Keep user-supplied driver tuning; TLS mode and the cell budget
		// remain governed by the settings for this particular control.
		_, exists := q[key]
		if !exists || key == "MAX JSON BYTES" {
			q[key] = values
		}
	}
	configured.RawQuery = q.Encode()
	sc.dsn = configured.String()
	return sc, nil
}

func safeFatal(t *testing.T, err error, s *models.PluginSettings, rawDSNs ...string) {
	t.Helper()
	t.Fatal(redactSensitiveText(safeError(err), s, rawDSNs...))
}

func hasTableVisible(t *testing.T, ctx context.Context, db *sql.DB, owner, table string) bool {
	t.Helper()
	var n int
	err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM all_objects WHERE owner=:1 AND object_name=:2 AND object_type IN ('TABLE','VIEW')", owner, table).Scan(&n)
	if err != nil {
		t.Fatalf("catalog visibility query for %s.%s failed: %s", owner, table, safeError(err))
	}
	return n > 0
}

func runQueryJSON(ctx context.Context, d *Datasource, refID string, rawSQL string, format string) backend.DataResponse {
	payload, _ := json.Marshal(map[string]string{"rawSql": rawSQL, "format": format})
	return d.query(ctx, backend.DataQuery{RefID: refID, JSON: payload})
}

func callResourceJSON(t *testing.T, ctx context.Context, d *Datasource, path string, rawURL string, out any) int {
	t.Helper()
	status := 0
	var body []byte
	err := d.CallResource(ctx, &backend.CallResourceRequest{
		Method: "GET",
		Path:   path,
		URL:    rawURL,
	}, backend.CallResourceResponseSenderFunc(func(r *backend.CallResourceResponse) error {
		status = r.Status
		body = slices.Clone(r.Body)
		return nil
	}))
	if err != nil {
		t.Fatalf("CallResource(%s) unexpected error: %s", path, safeError(err))
	}
	if out != nil && len(body) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("CallResource(%s) invalid JSON body: %v", path, err)
		}
	}
	return status
}

// runModernJSONSuite tests native JSON on 21c+ and SQL BOOLEAN (as 1/0) on 23ai/26ai+.
func runModernJSONSuite(t *testing.T, ctx context.Context, db *sql.DB, d *Datasource, s *models.PluginSettings, rawDSN string, major int) {
	t.Helper()

	if major >= 23 {
		// Verify native SQL BOOLEAN (23ai/26ai+).
		boolResp := runQueryJSON(ctx, d, "BOOL", "SELECT TRUE AS b_true, FALSE AS b_false, CAST(NULL AS BOOLEAN) AS b_null FROM dual", "table")
		if boolResp.Error != nil {
			t.Fatalf("native BOOLEAN query failed: %v", boolResp.Error)
		}
		if len(boolResp.Frames) != 1 || boolResp.Frames[0].Rows() != 1 {
			t.Fatal("expected 1 row from native BOOLEAN query")
		}
		// go-ora negotiates a pre-23 TTC field version, so the server itself
		// down-converts BOOLEAN to NUMBER 1/0/NULL (indistinguishable in metadata).
		fields := boolResp.Frames[0].Fields
		for col, want := range []float64{1, 0} {
			got, err := fields[col].FloatAt(0)
			if fields[col].NilAt(0) || !fields[col].Type().Numeric() || err != nil || got != want {
				t.Fatalf("unexpected BOOLEAN column %d: type=%s", col, fields[col].Type())
			}
		}
		if !fields[2].NilAt(0) {
			t.Fatal("NULL BOOLEAN became non-null")
		}

	}
	// Verify >32 KiB native JSON does not silently truncate and decodes as valid UTF-8 JSON.
	parts := make([]string, 10)
	for j := range parts {
		parts[j] = "TO_CLOB(RPAD('a', 4000, 'b'))"
	}
	bigSQL := "SELECT JSON_OBJECT('pad' VALUE " + strings.Join(parts, " || ") + " RETURNING JSON) AS j, CAST(NULL AS JSON) AS jn FROM dual"
	r := runQueryJSON(ctx, d, "B", bigSQL, "table")
	if r.Error != nil {
		t.Fatal(r.Error)
	}
	if len(r.Frames) != 1 || r.Frames[0].Rows() != 1 {
		t.Fatal("expected 1 row from native JSON query")
	}
	gotPtr, ok := r.Frames[0].Fields[0].At(0).(*string)
	if !ok || gotPtr == nil {
		t.Fatal("unexpected >32KiB JSON result: nil or wrong type")
	}
	if len(*gotPtr) != 40010 || !json.Valid([]byte(*gotPtr)) {
		t.Fatalf("unexpected >32KiB JSON result len=%d valid=%v", len(*gotPtr), json.Valid([]byte(*gotPtr)))
	}
	if !r.Frames[0].Fields[1].NilAt(0) {
		t.Fatal("expected NULL native JSON to remain nil")
	}

	// Verify seeded CG_METRICS.MODERN_TYPES when accessible to the test user.
	if hasTableVisible(t, ctx, db, "CG_METRICS", "MODERN_TYPES") {
		r2 := runQueryJSON(ctx, d, "C", "SELECT id, json_value FROM CG_METRICS.MODERN_TYPES ORDER BY id", "table")
		if r2.Error != nil {
			t.Fatal(r2.Error)
		}
		if len(r2.Frames) != 1 || r2.Frames[0].Rows() != 2 {
			t.Fatal("expected 2 rows in MODERN_TYPES")
		}
		j0, ok := r2.Frames[0].Fields[1].At(0).(*string)
		if !ok || j0 == nil || *j0 != `{"language":"id","message":"Selamat pagi"}` {
			t.Fatalf("unexpected MODERN_TYPES json_value row 0: %v", j0)
		}
		if !r2.Frames[0].Fields[1].NilAt(1) {
			t.Fatal("expected MODERN_TYPES json_value row 1 to be nil")
		}
	}

	// Verify >=20 MiB native JSON (~21 MiB generated server-side) stays well under
	// allocation budget (<8 MiB delta), emits a truncation notice, and leaves the
	// same physical connection healthy for subsequent queries.
	var sidBefore string
	if err := db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','SID') FROM dual").Scan(&sidBefore); err != nil {
		safeFatal(t, err, s, rawDSN)
	}
	hugeSQL := "SELECT JSON_ARRAYAGG(RPAD('x', 4000, 'y') RETURNING JSON) AS j FROM (SELECT LEVEL FROM dual CONNECT BY LEVEL <= 5500)"
	dHuge := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 30, MaxRows: 10000}}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r3 := runQueryJSON(ctx, &dHuge, "D", hugeSQL, "table")
	runtime.ReadMemStats(&after)
	if r3.Error != nil {
		t.Fatal(r3.Error)
	}
	totalAllocDelta := after.TotalAlloc - before.TotalAlloc
	var heapAllocDelta uint64
	if after.HeapAlloc > before.HeapAlloc {
		heapAllocDelta = after.HeapAlloc - before.HeapAlloc
	}
	const maxAllocBudget = 8 * 1024 * 1024
	t.Logf("21 MiB native JSON query: TotalAlloc delta=%.2f MiB, HeapAlloc delta=%.2f MiB",
		float64(totalAllocDelta)/(1024*1024), float64(heapAllocDelta)/(1024*1024))
	if totalAllocDelta >= maxAllocBudget {
		t.Fatalf("TotalAlloc delta %d >= %d bytes for ~21 MiB native JSON", totalAllocDelta, maxAllocBudget)
	}
	if heapAllocDelta >= maxAllocBudget {
		t.Fatalf("HeapAlloc delta %d >= %d bytes for ~21 MiB native JSON", heapAllocDelta, maxAllocBudget)
	}
	if len(r3.Frames) != 1 || r3.Frames[0].Meta == nil || len(r3.Frames[0].Meta.Notices) == 0 {
		t.Fatal("expected truncation notice for >=20 MiB native JSON")
	}
	gotHuge, ok := r3.Frames[0].Fields[0].At(0).(*string)
	if !ok || gotHuge == nil || !utf8.ValidString(*gotHuge) || !strings.HasSuffix(*gotHuge, "…[truncated]") {
		t.Fatal("expected valid UTF-8 truncated >=20 MiB native JSON")
	}
	if hasTableVisible(t, ctx, db, "CG_METRICS", "SERVER_METRICS") {
		var metricCount int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM CG_METRICS.SERVER_METRICS").Scan(&metricCount); err != nil {
			t.Fatalf("follow-up query on reused connection failed: %s", redactSensitiveText(safeError(err), s, rawDSN))
		}
		if metricCount == 0 {
			t.Fatal("expected seeded rows from follow-up query")
		}
	}
	var sidAfter string
	if err := db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','SID') FROM dual").Scan(&sidAfter); err != nil {
		safeFatal(t, err, s, rawDSN)
	}
	if sidAfter != sidBefore {
		t.Fatalf("expected same physical session SID=%s, got %s", sidBefore, sidAfter)
	}
}

// Set CRIMSONGATE_TEST_DSNS to semicolon-separated go-ora URLs. Never log URLs.
func TestOracleIntegration(t *testing.T) {
	env := os.Getenv("CRIMSONGATE_TEST_DSNS")
	if env == "" {
		t.Skip("CRIMSONGATE_TEST_DSNS is unset (use CG_IT_<VER>_* with TestOracleIntegrationMatrix)")
	}
	for i, dsn := range strings.Split(env, ";") {
		dsn = strings.TrimSpace(dsn)
		if dsn == "" {
			continue
		}
		t.Run(string(rune('A'+i)), func(t *testing.T) {
			settings, err := parseDSNToSettings(dsn)
			if err != nil {
				safeFatal(t, err, nil, dsn)
			}
			c, err := integrationConnector(settings, dsn)
			if err != nil {
				safeFatal(t, err, settings, dsn)
			}
			db := sql.OpenDB(c)
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(1)
			defer func() { _ = db.Close() }()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if e := db.PingContext(ctx); e != nil {
				safeFatal(t, e, nil, dsn)
			}
			d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 10, MaxRows: 10000}}
			ver, e := d.version(ctx)
			if e != nil {
				safeFatal(t, e, nil, dsn)
			}
			if hasTableVisible(t, ctx, db, "CG_METRICS", "SERVER_METRICS") {
				for _, format := range []string{"table", "time_series"} {
					r := runQueryJSON(ctx, &d, "A", `SELECT ts AS "time", host, cpu, mem FROM CG_METRICS.SERVER_METRICS ORDER BY ts`, format)
					if r.Error != nil {
						t.Fatal(r.Error)
					}
					if len(r.Frames) != 1 || r.Frames[0].Rows() == 0 {
						t.Fatal("expected seeded metrics")
					}
				}
			} else if isTruthyEnv(os.Getenv("CG_IT_REQUIRE_SEED")) {
				t.Fatal("CG_METRICS.SERVER_METRICS not visible while CG_IT_REQUIRE_SEED=1")
			}
			major, err := parseOracleMajor(ver)
			if err != nil {
				safeFatal(t, err, nil, dsn)
			}
			if isTruthyEnv(os.Getenv("CG_IT_REQUIRE_SEED")) {
				verifyRequiredSeeds(t, ctx, db, major)
			}
			if major >= 21 {
				runModernJSONSuite(t, ctx, db, &d, nil, dsn, major)
			}
		})
	}
}

// TestOracleIntegrationMatrix executes the Phase 2 live Oracle suite across 11g, 19c, 21c, and 26ai.
func TestOracleIntegrationMatrix(t *testing.T) {
	targets := loadIntegrationTargets(os.Getenv)
	if err := validateIntegrationTargets(targets); err != nil {
		t.Fatal(err)
	}
	if isTruthyEnv(os.Getenv("CG_IT_REQUIRE_TCPS")) {
		found := false
		requiredSlot := strings.ToLower(firstNonEmptyStr(os.Getenv("CG_IT_TCPS_VERSION"), "26ai"))
		if requiredSlot == "23ai" {
			requiredSlot = "26ai"
		}
		for _, tgt := range targets {
			found = found || (tgt.Slot == requiredSlot && tgt.Configured && tgt.TCPS.Configured)
		}
		if !found {
			t.Fatal("CG_IT_REQUIRE_TCPS=1 but no TCPS target configured")
		}
	}
	anyConfigured := false
	for _, tgt := range targets {
		if tgt.Configured {
			anyConfigured = true
			break
		}
	}
	if !anyConfigured && os.Getenv("CRIMSONGATE_TEST_DSNS") == "" {
		t.Skip("no CG_IT_<VER>_* targets configured (slots: 11g, 19c, 21c, 26ai)")
	}

	requireSeed := isTruthyEnv(os.Getenv("CG_IT_REQUIRE_SEED"))

	for _, tgt := range targets {
		t.Run(tgt.Slot, func(t *testing.T) {
			if !tgt.Configured {
				if tgt.Required {
					t.Fatalf("required Oracle matrix target %s is not configured (%s*)", tgt.Slot, tgt.EnvPrefix)
				}
				t.Skipf("Oracle %s not configured (%sDSN or %sHOST/PORT/USER/PASSWORD/SERVICE)", tgt.Slot, tgt.EnvPrefix, tgt.EnvPrefix)
			}
			if tgt.ConfigErr != nil {
				t.Fatalf("invalid %s configuration: %s", tgt.Slot, redactSensitiveText(tgt.ConfigErr.Error(), tgt.Settings, tgt.RawDSN))
			}

			db, settings, err := openIntegrationDB(tgt)
			if err != nil {
				safeFatal(t, err, tgt.Settings, tgt.RawDSN)
			}
			defer func() { _ = db.Close() }()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if err := db.PingContext(ctx); err != nil {
				safeFatal(t, err, settings, tgt.RawDSN)
			}

			d := &Datasource{db: db, settings: settings}
			ver, err := d.version(ctx)
			if err != nil {
				safeFatal(t, err, settings, tgt.RawDSN)
			}
			major, err := parseOracleMajor(ver)
			if err != nil {
				t.Fatalf("unparseable Oracle version %q", ver)
			}
			if !tgt.SkipVersionCheck && !matchesOracleSlot(tgt.Slot, major) {
				t.Fatalf("slot %s connected to unexpected Oracle version %s (major=%d)", tgt.Slot, ver, major)
			}
			if tgt.SkipVersionCheck {
				t.Logf("EXPLICIT OVERRIDE: %sSKIP_VERSION_CHECK bypasses slot version validation", tgt.EnvPrefix)
			}
			t.Logf("Oracle %s target verified: version=%s major=%d", tgt.Slot, ver, major)

			hasMetricsSeed := hasTableVisible(t, ctx, db, "CG_METRICS", "SERVER_METRICS")
			hasTypeZooSeed := hasTableVisible(t, ctx, db, "CG_METRICS", "TYPE_ZOO")
			if requireSeed {
				verifyRequiredSeeds(t, ctx, db, major)
			}
			if requireSeed && (!hasMetricsSeed || !hasTypeZooSeed) {
				t.Fatalf("expected seeded CG_METRICS.SERVER_METRICS and CG_METRICS.TYPE_ZOO on %s", tgt.Slot)
			}

			t.Run("HealthAndResources", func(t *testing.T) {
				hr, hErr := d.CheckHealth(ctx, &backend.CheckHealthRequest{})
				if hErr != nil || hr.Status != backend.HealthStatusOk || !strings.HasPrefix(hr.Message, "Connected. Oracle ") {
					t.Fatalf("CheckHealth unexpected: status=%v msg=%q err=%v", hr.Status, redactSensitiveText(hr.Message, settings, tgt.RawDSN), hErr)
				}

				var verRes map[string]string
				if st := callResourceJSON(t, ctx, d, "version", "http://plugin/version", &verRes); st != 200 || verRes["version"] != ver {
					t.Fatalf("/version status=%d body=%v, want %s", st, verRes, ver)
				}

				var sysTables []string
				if st := callResourceJSON(t, ctx, d, "tables", "http://plugin/tables?schema=SYS", &sysTables); st != 200 || !slices.Contains(sysTables, "DUAL") {
					t.Fatalf("/tables?schema=SYS status=%d, expected DUAL", st)
				}

				var dualCols []map[string]string
				if st := callResourceJSON(t, ctx, d, "columns", "http://plugin/columns?schema=SYS&table=DUAL", &dualCols); st != 200 || len(dualCols) != 1 || dualCols[0]["name"] != "DUMMY" {
					t.Fatalf("/columns?schema=SYS&table=DUAL status=%d cols=%v", st, dualCols)
				}

				// Bind-parameter SQL injection resistance on live Oracle catalog views.
				var sqliTables []string
				if st := callResourceJSON(t, ctx, d, "tables", "http://plugin/tables?schema=X%27+OR+1%3D1+--", &sqliTables); st != 200 || len(sqliTables) != 0 {
					t.Fatalf("expected 0 tables for injected schema name, status=%d count=%d", st, len(sqliTables))
				}

				if hasMetricsSeed {
					var schemas []string
					if st := callResourceJSON(t, ctx, d, "schemas", "http://plugin/schemas", &schemas); st != 200 || !slices.Contains(schemas, "CG_METRICS") {
						t.Fatalf("/schemas status=%d missing CG_METRICS", st)
					}
					var metricTables []string
					if st := callResourceJSON(t, ctx, d, "tables", "http://plugin/tables?schema=CG_METRICS", &metricTables); st != 200 || !slices.Contains(metricTables, "SERVER_METRICS") {
						t.Fatalf("/tables?schema=CG_METRICS status=%d missing SERVER_METRICS", st)
					}
				}
			})

			t.Run("DatatypesDualAndSeed", func(t *testing.T) {
				runDatatypeChecks(t, ctx, db, d, settings, tgt.RawDSN, major, hasTypeZooSeed)
			})

			t.Run("LargeLOBsOver64KiB", func(t *testing.T) {
				runLargeLOBChecks(t, ctx, d)
			})

			t.Run("MacrosTimeSeriesAndFill", func(t *testing.T) {
				runMacroAndTimeSeriesChecks(t, ctx, d, hasMetricsSeed)
			})

			t.Run("VariableQueriesAndRowLimiting", func(t *testing.T) {
				runVariableAndLimitChecks(t, ctx, db, d, major, hasMetricsSeed)
			})

			t.Run("NLSAndCharsetVariations", func(t *testing.T) {
				runNLSAndCharsetChecks(t, ctx, db, d, settings, tgt.RawDSN)
			})

			t.Run("SessionTimeZoneAndTimeout", func(t *testing.T) {
				runSessionTZAndTimeoutChecks(t, ctx, db, settings, tgt, hasTableVisible(t, ctx, db, "CG_METRICS", "SLOW_QUERY"))
			})

			t.Run("TCPSConnectivity", func(t *testing.T) {
				runTCPSChecks(t, ctx, settings, tgt)
			})
		})
	}
}

func runDatatypeChecks(t *testing.T, ctx context.Context, db *sql.DB, d *Datasource, s *models.PluginSettings, rawDSN string, major int, hasTypeZooSeed bool) {
	t.Helper()

	var ncharCS string
	if err := db.QueryRowContext(ctx, "SELECT value FROM nls_database_parameters WHERE parameter = 'NLS_NCHAR_CHARACTERSET'").Scan(&ncharCS); err != nil {
		safeFatal(t, err, s, rawDSN)
	}

	sqlDual := `SELECT
		CAST(42 AS NUMBER(10,0)) AS int_pos,
		CAST(-9007199254740993 AS NUMBER(18,0)) AS int_exact64,
		CAST(12345678901234567890123456789012345678 AS NUMBER(38,0)) AS num_p38,
		CAST(12345.678901 AS NUMBER(18,6)) AS dec_val,
		TO_BINARY_FLOAT('3.25') AS bf_val,
		BINARY_FLOAT_NAN AS bf_nan,
		BINARY_FLOAT_INFINITY AS bf_inf,
		-BINARY_FLOAT_INFINITY AS bf_ninf,
		TO_BINARY_DOUBLE('6.125') AS bd_val,
		BINARY_DOUBLE_NAN AS bd_nan,
		BINARY_DOUBLE_INFINITY AS bd_inf,
		-BINARY_DOUBLE_INFINITY AS bd_ninf,
		TO_DATE('2024-01-02 03:04:05', 'YYYY-MM-DD HH24:MI:SS') AS dt_val,
		TIMESTAMP '2024-01-02 03:04:05.123456' AS ts_val,
		TO_TIMESTAMP_TZ('2024-01-02 10:04:05.123456 +07:00', 'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM') AS tstz_val,
		CAST(TO_TIMESTAMP_TZ('2024-01-02 10:04:05.123456 +07:00', 'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM') AS TIMESTAMP(6) WITH LOCAL TIME ZONE) AS tsltz_val,
		INTERVAL '2-3' YEAR(3) TO MONTH AS iym_val,
		INTERVAL '4 05:06:07.123456' DAY(3) TO SECOND(6) AS ids_val,
		CAST('CG' AS CHAR(8)) AS char_val,
		CAST(UNISTR('A\03A9') AS NCHAR(8)) AS nchar_val,
		CAST(UNISTR('Terima kasih \00E9 \4E2D\6587') AS NVARCHAR2(100)) AS nv_val,
		HEXTORAW('000102037F80FEFF') AS raw_val,
		CAST(NULL AS NUMBER(10,0)) AS null_int,
		CAST(NULL AS TIMESTAMP(6)) AS null_ts,
		CAST(NULL AS VARCHAR2(16)) AS null_str
	FROM dual`

	r := runQueryJSON(ctx, d, "DT", sqlDual, "table")
	if r.Error != nil {
		t.Fatalf("dual datatype query failed: %v", r.Error)
	}
	if len(r.Frames) != 1 || r.Frames[0].Rows() != 1 {
		t.Fatalf("expected 1 row, got frames=%d", len(r.Frames))
	}
	f := r.Frames[0]

	if v, ok := f.Fields[0].At(0).(*int64); !ok || v == nil || *v != 42 {
		t.Fatalf("int_pos=%v, want int64(42)", f.Fields[0].At(0))
	}
	// Integers outside the float64/JS safe range are returned as exact decimal strings (v1.1.0+).
	if v, ok := f.Fields[1].At(0).(*string); !ok || v == nil || *v != "-9007199254740993" {
		t.Fatalf("int_exact64=%v, want exact string -9007199254740993", f.Fields[1].At(0))
	}
	if v, ok := f.Fields[2].At(0).(*string); !ok || v == nil || *v != "12345678901234567890123456789012345678" {
		t.Fatalf("num_p38=%v, want exact string", f.Fields[2].At(0))
	}
	if v, ok := f.Fields[3].At(0).(*float64); !ok || v == nil || math.Abs(*v-12345.678901) > 1e-9 {
		t.Fatalf("dec_val=%v, want 12345.678901", f.Fields[3].At(0))
	}
	if v, ok := f.Fields[4].At(0).(*float64); !ok || v == nil || *v != 3.25 {
		t.Fatalf("bf_val=%v, want 3.25", f.Fields[4].At(0))
	}
	if v, ok := f.Fields[5].At(0).(*float64); !ok || v == nil || !math.IsNaN(*v) {
		t.Fatalf("bf_nan=%v, want NaN", f.Fields[5].At(0))
	}
	if v, ok := f.Fields[6].At(0).(*float64); !ok || v == nil || !math.IsInf(*v, 1) {
		t.Fatalf("bf_inf=%v, want +Inf", f.Fields[6].At(0))
	}
	if v, ok := f.Fields[7].At(0).(*float64); !ok || v == nil || !math.IsInf(*v, -1) {
		t.Fatalf("bf_ninf=%v, want -Inf", f.Fields[7].At(0))
	}
	if v, ok := f.Fields[8].At(0).(*float64); !ok || v == nil || *v != 6.125 {
		t.Fatalf("bd_val=%v, want 6.125", f.Fields[8].At(0))
	}
	if v, ok := f.Fields[9].At(0).(*float64); !ok || v == nil || !math.IsNaN(*v) {
		t.Fatalf("bd_nan=%v, want NaN", f.Fields[9].At(0))
	}
	if v, ok := f.Fields[10].At(0).(*float64); !ok || v == nil || !math.IsInf(*v, 1) {
		t.Fatalf("bd_inf=%v, want +Inf", f.Fields[10].At(0))
	}
	if v, ok := f.Fields[11].At(0).(*float64); !ok || v == nil || !math.IsInf(*v, -1) {
		t.Fatalf("bd_ninf=%v, want -Inf", f.Fields[11].At(0))
	}

	dtVal, ok := f.Fields[12].At(0).(*time.Time)
	if !ok || dtVal == nil || dtVal.Year() != 2024 || dtVal.Month() != 1 || dtVal.Day() != 2 || dtVal.Hour() != 3 || dtVal.Minute() != 4 || dtVal.Second() != 5 {
		t.Fatalf("dt_val=%v", dtVal)
	}
	tsVal, ok := f.Fields[13].At(0).(*time.Time)
	if !ok || tsVal == nil || tsVal.Nanosecond() != 123456000 {
		t.Fatalf("ts_val=%v, want .123456s", tsVal)
	}
	wantUTC := time.Date(2024, 1, 2, 3, 4, 5, 123456000, time.UTC)
	if tstz, ok := f.Fields[14].At(0).(*time.Time); !ok || tstz == nil || !tstz.UTC().Equal(wantUTC) {
		t.Fatalf("tstz_val=%v, want UTC %v", tstz, wantUTC)
	}
	if tsltz, ok := f.Fields[15].At(0).(*time.Time); !ok || tsltz == nil || !tsltz.UTC().Equal(wantUTC) {
		t.Fatalf("tsltz_val=%v, want UTC %v", tsltz, wantUTC)
	}

	if iym, ok := f.Fields[16].At(0).(*string); !ok || iym == nil || !strings.Contains(*iym, "2") || !strings.Contains(*iym, "3") {
		t.Fatalf("iym_val=%v", f.Fields[16].At(0))
	}
	if ids, ok := f.Fields[17].At(0).(*string); !ok || ids == nil || !strings.Contains(*ids, "4") || !strings.Contains(*ids, "05:06:07") {
		t.Fatalf("ids_val=%v", f.Fields[17].At(0))
	}
	if ch, ok := f.Fields[18].At(0).(*string); !ok || ch == nil || *ch != "CG      " {
		t.Fatalf("char_val=%q, want %q", lenPtrStr(ch), "CG      ")
	}
	if nch, ok := f.Fields[19].At(0).(*string); !ok || nch == nil || !utf8.ValidString(*nch) {
		t.Fatalf("nchar_val invalid UTF-8")
	} else if strings.Contains(strings.ToUpper(ncharCS), "UTF") && !strings.HasPrefix(*nch, "AΩ") {
		t.Fatalf("nchar_val=%q, want prefix AΩ", *nch)
	}
	if nv, ok := f.Fields[20].At(0).(*string); !ok || nv == nil || !utf8.ValidString(*nv) {
		t.Fatalf("nv_val invalid UTF-8")
	} else if strings.Contains(strings.ToUpper(ncharCS), "UTF") && *nv != "Terima kasih é 中文" {
		t.Fatalf("nv_val=%q, want Unicode string", *nv)
	}
	if rawHex, ok := f.Fields[21].At(0).(*string); !ok || rawHex == nil || *rawHex != "hex:000102037f80feff" {
		t.Fatalf("raw_val=%v, want hex:000102037f80feff", f.Fields[21].At(0))
	}
	if !f.Fields[22].NilAt(0) || !f.Fields[23].NilAt(0) || !f.Fields[24].NilAt(0) {
		t.Fatal("expected explicit NULL columns to remain nil")
	}

	if hasTypeZooSeed {
		rz := runQueryJSON(ctx, d, "ZOO", "SELECT id, integer_value, decimal_value, float_value, double_value, varchar_value, nvarchar_value, char_value, nchar_value, clob_value, nclob_value, blob_value, raw_value, date_value, timestamp_value, timestamptz_value, timestampltz_value, intervalym_value, intervalds_value FROM CG_METRICS.TYPE_ZOO ORDER BY id", "table")
		if rz.Error != nil {
			t.Fatalf("TYPE_ZOO query failed: %v", rz.Error)
		}
		if len(rz.Frames) != 1 || rz.Frames[0].Rows() != 3 {
			t.Fatalf("expected 3 rows in TYPE_ZOO, got %d", len(rz.Frames))
		}
		zf := rz.Frames[0]
		// Row 1 (index 1) has id=2 and NULL in every payload column.
		for colIdx := 1; colIdx < len(zf.Fields); colIdx++ {
			if !zf.Fields[colIdx].NilAt(1) {
				t.Fatalf("TYPE_ZOO row id=2 col %s expected nil", zf.Fields[colIdx].Name)
			}
		}
		if blobStr, ok := zf.Fields[11].At(0).(*string); !ok || blobStr == nil || *blobStr != "hex:000102037f80feff" {
			t.Fatalf("TYPE_ZOO blob_value=%v", zf.Fields[11].At(0))
		}
		if negInt, ok := zf.Fields[1].At(2).(*int64); !ok || negInt == nil || *negInt != -7 {
			t.Fatalf("TYPE_ZOO negative integer_value=%v, want -7", zf.Fields[1].At(2))
		}
	}

	if major >= 21 {
		runModernJSONSuite(t, ctx, db, d, s, rawDSN, major)
	}
}

func runLargeLOBChecks(t *testing.T, ctx context.Context, d *Datasource) {
	t.Helper()

	// Many LOB rows span several budgeted fetch batches; none may be lost or reordered.
	multi := runQueryJSON(ctx, d, "LOBROWS", "SELECT LEVEL AS n, TO_CLOB(RPAD(TO_CHAR(LEVEL), 100, 'r')) AS c FROM dual CONNECT BY LEVEL <= 120 ORDER BY 1", "table")
	if multi.Error != nil {
		t.Fatalf("multirow LOB query failed: %s", safeError(multi.Error))
	}
	if len(multi.Frames) != 1 || multi.Frames[0].Rows() != 120 {
		t.Fatal("multirow LOB query must return 120 rows")
	}
	for _, row := range []int{0, 24, 25, 39, 40, 119} {
		got, ok := multi.Frames[0].Fields[1].ConcreteAt(row)
		want := fmt.Sprint(row + 1)
		want += strings.Repeat("r", 100-len(want))
		if !ok || got.(string) != want {
			t.Fatalf("multirow LOB row %d has unexpected content", row)
		}
	}

	// 18 * 4000 = 72,000 bytes (> 64 KiB locator threshold) for CLOB, NCLOB, and BLOB.
	clobParts := make([]string, 18)
	for i := range clobParts {
		clobParts[i] = fmt.Sprintf("TO_CLOB(RPAD('%d', 4000, 'c'))", i%10)
	}
	nclobParts := make([]string, 36)
	for i := range nclobParts {
		nclobParts[i] = fmt.Sprintf("TO_NCLOB(RPAD('%d', 2000, 'n'))", i%10)
	}
	lobSQL := fmt.Sprintf(`SELECT
		(%s) AS big_clob,
		(TO_NCLOB(UNISTR('ID\03A9:')) || %s) AS big_nclob,
		(SELECT XMLSERIALIZE(CONTENT XMLAGG(XMLELEMENT("b", RPAD('a', 4000, 'z')) ORDER BY lvl) AS BLOB)
		   FROM (SELECT LEVEL AS lvl FROM dual CONNECT BY LEVEL <= 18)) AS big_blob
	FROM dual`, strings.Join(clobParts, " || "), strings.Join(nclobParts, " || "))

	r := runQueryJSON(ctx, d, "LOB64K", lobSQL, "table")
	if r.Error != nil {
		t.Fatalf(">64KiB LOB query failed: %v", r.Error)
	}
	if len(r.Frames) != 1 || r.Frames[0].Rows() != 1 {
		t.Fatal("expected 1 row from >64KiB LOB query")
	}
	clobVal, ok := r.Frames[0].Fields[0].At(0).(*string)
	if !ok || clobVal == nil || len(*clobVal) != 72000 || !strings.HasPrefix(*clobVal, "0ccc") || !strings.HasSuffix(*clobVal, "cccc") {
		t.Fatalf("unexpected >64KiB CLOB len=%d", lenPtr(clobVal))
	}
	nclobVal, ok := r.Frames[0].Fields[1].At(0).(*string)
	if !ok || nclobVal == nil || len(*nclobVal) < 72004 || !utf8.ValidString(*nclobVal) || !strings.HasSuffix(*nclobVal, "nnnn") {
		t.Fatalf("unexpected >64KiB NCLOB len=%d", lenPtr(nclobVal))
	}
	blobVal, ok := r.Frames[0].Fields[2].At(0).(*string)
	// 18 * len("<b>" + 4000 + "</b>") = 18 * 4007 = 72,126 raw bytes -> "hex:" + 144,252 hex chars.
	if !ok || blobVal == nil || !strings.HasPrefix(*blobVal, "hex:3c623e617a") || len(*blobVal) < 4+2*65536 {
		t.Fatalf("unexpected >64KiB BLOB len=%d", lenPtr(blobVal))
	}

	// Empty, NULL, and multi-row LOBs must retain distinct empty/null values.
	edge := runQueryJSON(ctx, d, "LOB_EDGE", `SELECT EMPTY_CLOB(), EMPTY_BLOB(), TO_CLOB(NULL), TO_BLOB(NULL), TO_NCLOB(UNISTR('A\03A9\4E2D')) FROM dual CONNECT BY LEVEL <= 3`, "table")
	if edge.Error != nil || len(edge.Frames) != 1 || edge.Frames[0].Rows() != 3 {
		t.Fatalf("multi-row empty/null LOB fetch failed: %v", edge.Error)
	}
	for row := 0; row < 3; row++ {
		f := edge.Frames[0]
		for _, col := range []int{0, 1} {
			v, ok := f.Fields[col].At(row).(*string)
			want := ""
			if col == 1 {
				want = "hex:"
			}
			if !ok || v == nil || *v != want {
				t.Fatalf("empty LOB column %d row %d was not preserved", col, row)
			}
		}
		if !f.Fields[2].NilAt(row) || !f.Fields[3].NilAt(row) {
			t.Fatal("NULL LOB became non-null")
		}
		v, ok := f.Fields[4].At(row).(*string)
		if !ok || v == nil || *v != "AΩ中" {
			t.Fatal("multi-row Unicode NCLOB mismatch")
		}
	}
	// Position a two-byte codepoint across the 1 MiB cap and across driver chunks.
	unicodeParts := make([]string, 262)
	for i := range unicodeParts {
		unicodeParts[i] = "TO_NCLOB(RPAD('x',4000,'x'))"
	}
	boundarySQL := "SELECT " + strings.Join(unicodeParts, " || ") + " || TO_NCLOB(RPAD('x',575,'x')) || TO_NCLOB(UNISTR('\\00E9')) || TO_NCLOB(RPAD('y',4000,'y')) FROM dual"
	boundary := runQueryJSON(ctx, d, "LOB_UTF8_BOUNDARY", boundarySQL, "table")
	if boundary.Error != nil || len(boundary.Frames) != 1 || boundary.Frames[0].Rows() != 1 {
		t.Fatalf("Unicode LOB cap query failed: %v", boundary.Error)
	}
	bv, ok := boundary.Frames[0].Fields[0].At(0).(*string)
	if !ok || bv == nil || *bv != strings.Repeat("x", maxCellBytes-1)+truncatedSuffix {
		t.Fatal("UTF-8 NCLOB cut must back up before split multibyte codepoint")
	}
	chunkParts := make([]string, 40)
	for i := range chunkParts {
		chunkParts[i] = "TO_NCLOB(RPAD(UNISTR('\\00E9'),1999,UNISTR('\\00E9')))"
	}
	chunk := runQueryJSON(ctx, d, "LOB_UTF8_CHUNK", "SELECT "+strings.Join(chunkParts, " || ")+" FROM dual CONNECT BY LEVEL <= 2", "table")
	if chunk.Error != nil || len(chunk.Frames) != 1 || chunk.Frames[0].Rows() != 2 {
		t.Fatalf("multi-row Unicode chunk query failed: %v", chunk.Error)
	}
	for row := 0; row < 2; row++ {
		v, ok := chunk.Frames[0].Fields[0].At(row).(*string)
		if !ok || v == nil || *v != strings.Repeat("é", 1999*40) {
			t.Fatal("multibyte LOB chunk decoding corrupted data")
		}
	}

	var sidBefore string
	if err := d.db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','SID') FROM dual").Scan(&sidBefore); err != nil {
		t.Fatal(safeError(err))
	}
	// >1 MiB CLOB (265 * 4000 = 1,060,000 bytes > maxCellBytes=1,048,576) must emit truncation notice and stay valid UTF-8.
	overCapParts := make([]string, 265)
	for i := range overCapParts {
		overCapParts[i] = "TO_CLOB(RPAD('x', 3999, 'y')) || TO_CLOB(UNISTR('\\00E9'))"
	}
	runtime.GC()
	var heapBefore, heapAfter runtime.MemStats
	runtime.ReadMemStats(&heapBefore)
	overCapResp := runQueryJSON(ctx, d, "LOB1M", "SELECT "+strings.Join(overCapParts, " || ")+" AS huge_clob FROM dual", "table")
	runtime.ReadMemStats(&heapAfter)
	if heapAfter.HeapAlloc > heapBefore.HeapAlloc+16<<20 {
		t.Fatalf("CLOB fetch heap growth %d exceeds 16MiB", heapAfter.HeapAlloc-heapBefore.HeapAlloc)
	}
	if overCapResp.Error != nil {
		t.Fatalf(">1MiB CLOB query failed: %v", overCapResp.Error)
	}
	if len(overCapResp.Frames) != 1 || overCapResp.Frames[0].Meta == nil || len(overCapResp.Frames[0].Meta.Notices) == 0 {
		t.Fatal("expected truncation notice for >1MiB CLOB")
	}
	hugeClob, ok := overCapResp.Frames[0].Fields[0].At(0).(*string)
	if !ok || hugeClob == nil || !utf8.ValidString(*hugeClob) || !strings.HasSuffix(*hugeClob, "…[truncated]") {
		t.Fatal("expected valid UTF-8 truncated >1MiB CLOB")
	}
	if len(*hugeClob) > maxCellBytes+len("…[truncated]") || strings.ContainsRune(*hugeClob, '\uFFFD') || !strings.Contains(*hugeClob, "é") {
		t.Fatal("CLOB multibyte cap boundary corrupted or cap exceeded")
	}
	var sidAfter string
	if err := d.db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','SID') FROM dual").Scan(&sidAfter); err != nil {
		t.Fatal(safeError(err))
	}
	if sidBefore != sidAfter {
		t.Fatal("CLOB truncation did not preserve the physical connection")
	}
	blob := runQueryJSON(ctx, d, "BLOB_CAP", `SELECT (SELECT XMLSERIALIZE(CONTENT XMLAGG(XMLELEMENT("b",RPAD('a',4000,'z')) ORDER BY lvl) AS BLOB) FROM (SELECT LEVEL lvl FROM dual CONNECT BY LEVEL <= 300)) FROM dual`, "table")
	if blob.Error != nil || len(blob.Frames) != 1 || blob.Frames[0].Rows() != 1 {
		t.Fatalf("over-cap BLOB fetch failed: %v", blob.Error)
	}
	value, ok := blob.Frames[0].Fields[0].At(0).(*string)
	if !ok || value == nil || !strings.HasPrefix(*value, "hex:") || len(*value) != 4+maxCellBytes || blob.Frames[0].Meta == nil || len(blob.Frames[0].Meta.Notices) == 0 {
		t.Fatal("over-cap BLOB must be bounded and report truncation")
	}
}

func lenPtr(s *string) int {
	if s == nil {
		return -1
	}
	return len(*s)
}

func runMacroAndTimeSeriesChecks(t *testing.T, ctx context.Context, d *Datasource, hasMetricsSeed bool) {
	t.Helper()

	baseFrom := time.Date(2025, 1, 15, 10, 0, 0, 0, time.UTC)
	baseTo := baseFrom.Add(3 * time.Minute)

	// 1. Validate all scalar/filter macros against live Oracle SQL parser across 11g/19c/21c/26ai.
	macroSQL := `SELECT
		$__timeFrom() AS t_from,
		$__timeTo() AS t_to,
		$__unixEpochFrom() AS u_from,
		$__unixEpochTo() AS u_to,
		$__unixEpochNanoFrom() AS un_from,
		$__unixEpochNanoTo() AS un_to,
		'$__interval' AS iv_txt,
		$__interval_ms AS iv_ms
	FROM dual
	WHERE $__timeFilter(TIMESTAMP '2025-01-15 10:01:00 +00:00')
	  AND $__unixEpochFilter(` + strconv.FormatInt(baseFrom.Add(time.Minute).Unix(), 10) + `)
	  AND $__unixEpochNanoFilter(` + strconv.FormatInt(baseFrom.Add(time.Minute).UnixNano(), 10) + `)`
	qMacroPayload, _ := json.Marshal(map[string]string{"rawSql": macroSQL, "format": "table"})
	macroResp := d.query(ctx, backend.DataQuery{
		RefID:     "MAC",
		Interval:  time.Minute,
		TimeRange: backend.TimeRange{From: baseFrom, To: baseTo},
		JSON:      qMacroPayload,
	})
	if macroResp.Error != nil {
		t.Fatalf("all-macros dual query failed: %v", macroResp.Error)
	}
	if len(macroResp.Frames) != 1 || macroResp.Frames[0].Rows() != 1 {
		t.Fatalf("expected 1 row from macro filter query, got %d", len(macroResp.Frames))
	}

	// 2. Long-to-wide time series + $__timeGroupAlias + fill modes (NULL, previous, 0) with a missing middle bucket (minute +1 omitted).
	for _, tc := range []struct {
		fillArg  string
		wantMid1 *float64
	}{
		{fillArg: "NULL", wantMid1: nil},
		{fillArg: "previous", wantMid1: floatPtr(10)},
		{fillArg: "0", wantMid1: floatPtr(0)},
	} {
		longSQL := fmt.Sprintf(`WITH pts AS (
			SELECT TIMESTAMP '2025-01-15 10:00:10 +00:00' AS ts, 'web-1' AS host, 10 AS cpu FROM dual UNION ALL
			SELECT TIMESTAMP '2025-01-15 10:00:20 +00:00', 'web-2', 20 FROM dual UNION ALL
			SELECT TIMESTAMP '2025-01-15 10:02:05 +00:00', 'web-1', 30 FROM dual UNION ALL
			SELECT TIMESTAMP '2025-01-15 10:02:15 +00:00', 'web-2', 40 FROM dual
		)
		SELECT $__timeGroupAlias(ts, '1m', %s), host, AVG(cpu) AS cpu
		FROM pts
		WHERE $__timeFilter(ts)
		GROUP BY $__timeGroup(ts, '1m'), host
		ORDER BY 1, host`, tc.fillArg)
		payload, _ := json.Marshal(map[string]string{"rawSql": longSQL, "format": "time_series"})
		resp := d.query(ctx, backend.DataQuery{
			RefID:     "TS_" + tc.fillArg,
			Interval:  time.Minute,
			TimeRange: backend.TimeRange{From: baseFrom, To: baseTo},
			JSON:      payload,
		})
		if resp.Error != nil {
			t.Fatalf("long->wide time_series fill=%s failed: %v", tc.fillArg, resp.Error)
		}
		if len(resp.Frames) != 1 || resp.Frames[0].Meta == nil || resp.Frames[0].Meta.Type != data.FrameTypeTimeSeriesWide {
			t.Fatalf("fill=%s: expected TimeSeriesWide frame", tc.fillArg)
		}
		wf := resp.Frames[0]
		// Buckets: 10:00, 10:01 (filled), 10:02 -> 3 rows; fields: time + 2 host series = 3 fields.
		if wf.Rows() != 3 || len(wf.Fields) != 3 {
			t.Fatalf("fill=%s: got rows=%d fields=%d, want 3x3", tc.fillArg, wf.Rows(), len(wf.Fields))
		}
		mid := wf.Fields[1].At(1).(*float64)
		if tc.wantMid1 == nil {
			if mid != nil {
				t.Fatalf("fill=NULL: expected nil middle bucket, got %v", *mid)
			}
		} else if mid == nil || *mid != *tc.wantMid1 {
			t.Fatalf("fill=%s: middle bucket=%v, want %v", tc.fillArg, mid, *tc.wantMid1)
		}
	}

	// 3. Epoch time_series grouping ($__unixEpochGroupAlias).
	epBase := baseFrom.Unix()
	epochSQL := fmt.Sprintf(`WITH epts AS (
		SELECT %d AS ep, 5 AS val FROM dual UNION ALL
		SELECT %d AS ep, 15 AS val FROM dual
	)
	SELECT $__unixEpochGroupAlias(ep, '1m', 0), SUM(val) AS val
	FROM epts
	GROUP BY $__unixEpochGroup(ep, '1m')
	ORDER BY 1`, epBase+5, epBase+125)
	epPayload, _ := json.Marshal(map[string]string{"rawSql": epochSQL, "format": "time_series"})
	epResp := d.query(ctx, backend.DataQuery{
		RefID:     "EP",
		Interval:  time.Minute,
		TimeRange: backend.TimeRange{From: baseFrom, To: baseTo},
		JSON:      epPayload,
	})
	if epResp.Error != nil || len(epResp.Frames) != 1 || epResp.Frames[0].Rows() != 3 {
		t.Fatalf("unixEpochGroupAlias failed: err=%v", epResp.Error)
	}

	if hasMetricsSeed {
		seedResp := runQueryJSON(ctx, d, "SEED_TS", `SELECT ts AS "time", host, cpu FROM CG_METRICS.SERVER_METRICS ORDER BY ts, host`, "time_series")
		if seedResp.Error != nil || len(seedResp.Frames) != 1 || seedResp.Frames[0].Rows() == 0 || seedResp.Frames[0].Meta.Type != data.FrameTypeTimeSeriesWide {
			t.Fatalf("seeded SERVER_METRICS long->wide failed: err=%v", seedResp.Error)
		}
	}
}

func floatPtr(v float64) *float64 { return &v }

func runVariableAndLimitChecks(t *testing.T, ctx context.Context, db *sql.DB, d *Datasource, major int, hasMetricsSeed bool) {
	t.Helper()

	// Variable query (__text / __value + $__searchFilter LIKE pattern).
	varSQL := `SELECT * FROM (
		SELECT 'Server ' || LEVEL AS "__text", 'srv-0' || LEVEL AS "__value"
		FROM dual CONNECT BY LEVEL <= 5
	) WHERE "__value" LIKE 'srv-02%'`
	vr := runQueryJSON(ctx, d, "OracleVariableQueryEditor-VariableQuery", varSQL, "table")
	if vr.Error != nil || len(vr.Frames) != 1 || vr.Frames[0].Rows() != 1 {
		t.Fatalf("variable query failed: err=%v", vr.Error)
	}
	if txt, ok := vr.Frames[0].Fields[0].At(0).(*string); !ok || txt == nil || *txt != "Server 2" {
		t.Fatalf("variable __text=%v, want Server 2", vr.Frames[0].Fields[0].At(0))
	}
	if val, ok := vr.Frames[0].Fields[1].At(0).(*string); !ok || val == nil || *val != "srv-02" {
		t.Fatalf("variable __value=%v, want srv-02", vr.Frames[0].Fields[1].At(0))
	}

	if hasMetricsSeed && hasTableVisible(t, ctx, db, "CG_SALES", "CUSTOMERS") {
		custVar := runQueryJSON(ctx, d, "tempvar", `SELECT customer_name AS "__text", customer_id AS "__value" FROM CG_SALES.CUSTOMERS WHERE customer_name LIKE 'Customer 00%' ORDER BY customer_id`, "table")
		if custVar.Error != nil || len(custVar.Frames) != 1 || custVar.Frames[0].Rows() != 9 {
			t.Fatalf("seeded CUSTOMERS variable query failed: err=%v", custVar.Error)
		}
	}

	// ROWNUM wrapper works across all Oracle versions (11g, 19c, 21c, 26ai).
	rownumResp := runQueryJSON(ctx, d, "RN", `SELECT * FROM (SELECT LEVEL AS n FROM dual CONNECT BY LEVEL <= 10 ORDER BY LEVEL) WHERE ROWNUM <= 3`, "table")
	if rownumResp.Error != nil || len(rownumResp.Frames) != 1 || rownumResp.Frames[0].Rows() != 3 {
		t.Fatalf("ROWNUM limit query failed: err=%v", rownumResp.Error)
	}

	// FETCH FIRST n ROWS ONLY works on 12c+ (19c, 21c, 26ai) and fails cleanly on 11g (ORA-00933).
	fetchResp := runQueryJSON(ctx, d, "FF", `SELECT LEVEL AS n FROM dual CONNECT BY LEVEL <= 10 ORDER BY LEVEL FETCH FIRST 3 ROWS ONLY`, "table")
	if major >= 12 {
		if fetchResp.Error != nil || len(fetchResp.Frames) != 1 || fetchResp.Frames[0].Rows() != 3 {
			t.Fatalf("FETCH FIRST on Oracle %d failed: err=%v", major, fetchResp.Error)
		}
	} else {
		if fetchResp.Error == nil {
			t.Fatalf("expected FETCH FIRST to fail on Oracle %d (<12c)", major)
		}
	}

	// maxRows truncation notice.
	dCap := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 10, MaxRows: 4}}
	capResp := runQueryJSON(ctx, &dCap, "CAP", `SELECT LEVEL AS n FROM dual CONNECT BY LEVEL <= 10 ORDER BY LEVEL`, "table")
	if capResp.Error != nil {
		t.Fatalf("maxRows query failed: %v", capResp.Error)
	}
	if len(capResp.Frames) != 1 || capResp.Frames[0].Rows() != 4 || capResp.Frames[0].Meta == nil || len(capResp.Frames[0].Meta.Notices) == 0 {
		t.Fatalf("expected 4 rows and maxRows truncation notice, got rows=%d meta=%+v", capResp.Frames[0].Rows(), capResp.Frames[0].Meta)
	}
}

func runNLSAndCharsetChecks(t *testing.T, ctx context.Context, db *sql.DB, d *Datasource, s *models.PluginSettings, rawDSN string) {
	t.Helper()

	var dbCharset, ncharCharset string
	if err := db.QueryRowContext(ctx, "SELECT value FROM nls_database_parameters WHERE parameter = 'NLS_CHARACTERSET'").Scan(&dbCharset); err != nil {
		safeFatal(t, err, s, rawDSN)
	}
	if err := db.QueryRowContext(ctx, "SELECT value FROM nls_database_parameters WHERE parameter = 'NLS_NCHAR_CHARACTERSET'").Scan(&ncharCharset); err != nil {
		safeFatal(t, err, s, rawDSN)
	}
	t.Logf("NLS charsets: NLS_CHARACTERSET=%s NLS_NCHAR_CHARACTERSET=%s", dbCharset, ncharCharset)

	// Save every session NLS parameter: territory/language changes have dependent defaults.
	saved := map[string]string{}
	rows, err := db.QueryContext(ctx, "SELECT parameter,value FROM nls_session_parameters")
	if err != nil {
		safeFatal(t, err, s, rawDSN)
	}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			_ = rows.Close()
			safeFatal(t, err, s, rawDSN)
		}
		saved[key] = value
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		safeFatal(t, err, s, rawDSN)
	}
	t.Cleanup(func() {
		restoreCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		// Restore broad defaults first, then exact dependent values.
		keys := []string{"NLS_LANGUAGE", "NLS_TERRITORY"}
		for key := range saved {
			if key != "NLS_LANGUAGE" && key != "NLS_TERRITORY" {
				keys = append(keys, key)
			}
		}
		for _, key := range keys {
			if value, ok := saved[key]; ok {
				if _, err := db.ExecContext(restoreCtx, "ALTER SESSION SET "+key+" = '"+strings.ReplaceAll(value, "'", "''")+"'"); err != nil {
					t.Errorf("restore %s failed: %s", key, redactSensitiveText(safeError(err), s, rawDSN))
				}
			}
		}
	})

	alterStmts := []string{
		"ALTER SESSION SET NLS_DATE_LANGUAGE = 'GERMAN'",
		"ALTER SESSION SET NLS_SORT = 'BINARY_CI'",
		"ALTER SESSION SET NLS_TERRITORY = 'GERMANY'",
		"ALTER SESSION SET NLS_NUMERIC_CHARACTERS = ',.'",
		"ALTER SESSION SET NLS_DATE_FORMAT = 'DD.MM.RRRR HH24:MI:SS'",
		"ALTER SESSION SET NLS_TIMESTAMP_FORMAT = 'DD.MM.RRRR HH24:MI:SS,FF6'",
	}
	for _, stmt := range alterStmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			safeFatal(t, err, s, rawDSN)
		}
	}

	// Verify numeric decoding (comma decimal in session!), macro timestamps, and Latin-1/Unicode characters (works in both WE8ISO8859P1 and AL32UTF8!).
	nlsSQL := `SELECT
		CAST(12345.6789 AS NUMBER(12,4)) AS dec_num,
		TO_BINARY_DOUBLE(2.5) AS bd_num,
		SYSDATE AS sys_dt,
		SYSTIMESTAMP AS sys_ts,
		CHR(65) || UNISTR('\00C4\00D6\00DC\00DF\00E9') AS umlaut_nstr,
        TO_CHAR(SYSDATE, 'YYYY-MM-DD HH24:MI:SS') AS sys_dt_text
	FROM dual
	WHERE $__timeFilter(TIMESTAMP '2025-06-01 12:00:00 +00:00')`
	payload, _ := json.Marshal(map[string]string{"rawSql": nlsSQL, "format": "table"})
	resp := d.query(ctx, backend.DataQuery{
		RefID:     "NLS",
		TimeRange: backend.TimeRange{From: time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2025, 6, 2, 0, 0, 0, 0, time.UTC)},
		JSON:      payload,
	})
	if resp.Error != nil {
		t.Fatalf("query under non-default NLS failed: %v", resp.Error)
	}
	if len(resp.Frames) != 1 || resp.Frames[0].Rows() != 1 {
		t.Fatal("expected 1 row under non-default NLS")
	}
	decVal, ok := resp.Frames[0].Fields[0].At(0).(*float64)
	if !ok || decVal == nil || math.Abs(*decVal-12345.6789) > 1e-6 {
		t.Fatalf("NLS comma-decimal NUMBER failed: got %v", resp.Frames[0].Fields[0].At(0))
	}
	bdVal, ok := resp.Frames[0].Fields[1].At(0).(*float64)
	if !ok || bdVal == nil || *bdVal != 2.5 {
		t.Fatalf("NLS comma-decimal BINARY_DOUBLE failed: got %v", resp.Frames[0].Fields[1].At(0))
	}
	for _, index := range []int{2, 3} {
		value, ok := resp.Frames[0].Fields[index].At(0).(*time.Time)
		if !ok || value == nil || value.Year() < 2024 || value.Year() > time.Now().Year()+1 {
			t.Fatalf("NLS datetime column %d invalid: %v", index, value)
		}
	}
	dateText, ok := resp.Frames[0].Fields[5].At(0).(*string)
	if !ok || dateText == nil || resp.Frames[0].Fields[2].At(0).(*time.Time).Format("2006-01-02 15:04:05") != *dateText {
		t.Fatal("SYSDATE decoded wall clock differs from Oracle text")
	}
	if ts := resp.Frames[0].Fields[3].At(0).(*time.Time); time.Since(*ts) > 2*time.Minute || time.Until(*ts) > 2*time.Minute {
		t.Fatal("SYSTIMESTAMP instant differs from current time")
	}
	semantics := runQueryJSON(ctx, d, "NLS_SEMANTICS", `SELECT TO_DATE('02.März.2024','DD.MONTH.YYYY'), TO_TIMESTAMP_TZ('2024-01-02 10:04:05 +07:00','YYYY-MM-DD HH24:MI:SS TZH:TZM'), CAST(CASE WHEN NLSSORT('a')=NLSSORT('A') THEN 1 ELSE 0 END AS NUMBER(1,0)) FROM dual`, "table")
	if semantics.Error != nil || len(semantics.Frames) != 1 || semantics.Frames[0].Rows() != 1 {
		t.Fatalf("NLS language/sort/date query failed: %v", semantics.Error)
	}
	sf := semantics.Frames[0]
	date, ok := sf.Fields[0].At(0).(*time.Time)
	if !ok || date == nil || date.Year() != 2024 || date.Month() != 3 || date.Day() != 2 {
		t.Fatal("German text-to-date failed")
	}
	tz, ok := sf.Fields[1].At(0).(*time.Time)
	if !ok || tz == nil || !tz.UTC().Equal(time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatal("NLS TSTZ instant mismatch")
	}
	sort, ok := sf.Fields[2].At(0).(*int64)
	if !ok || sort == nil || *sort != 1 {
		t.Fatal("NLS_SORT=BINARY_CI must compare a/A equally")
	}
	umlaut, ok := resp.Frames[0].Fields[4].At(0).(*string)
	if !ok || umlaut == nil || !utf8.ValidString(*umlaut) {
		t.Fatalf("NLS string invalid UTF-8")
	}

	// Non-ASCII Latin-1 in VARCHAR2 (compatible with WE8ISO8859P1, WE8MSWIN1252, and AL32UTF8).
	if strings.Contains(dbCharset, "UTF8") || strings.Contains(dbCharset, "8859P1") || strings.Contains(dbCharset, "WIN1252") {
		latinResp := runQueryJSON(ctx, d, "CHARSET", "SELECT CAST(UNISTR('\\00C4\\00D6\\00DC\\00DF\\00E9') AS VARCHAR2(20)) AS v FROM dual", "table")
		if latinResp.Error != nil {
			t.Fatalf("VARCHAR2 charset transcoding query failed: %v", latinResp.Error)
		}
		gotLatin, ok := latinResp.Frames[0].Fields[0].At(0).(*string)
		if !ok || gotLatin == nil || !utf8.ValidString(*gotLatin) || *gotLatin != "ÄÖÜßé" {
			t.Fatalf("VARCHAR2 charset transcoding got=%q, want ÄÖÜßé (charset=%s)", lenPtrStr(gotLatin), dbCharset)
		}
	}
}

func lenPtrStr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func runSessionTZAndTimeoutChecks(t *testing.T, ctx context.Context, db *sql.DB, base *models.PluginSettings, tgt integrationTarget, hasSlowView bool) {
	t.Helper()

	// 1. SessionTimeZone via connector(PluginSettings).
	for _, tc := range []struct {
		zone         string
		wantLocalTxt string
	}{
		{zone: "+00:00", wantLocalTxt: "2024-01-02 03:04:05"},
		{zone: "+07:00", wantLocalTxt: "2024-01-02 10:04:05"},
	} {
		s := clonePluginSettings(base)
		s.SessionTimeZone = tc.zone
		c, err := integrationConnector(s, tgt.RawDSN)
		if err != nil {
			safeFatal(t, err, s, tgt.RawDSN)
		}
		tzDB := sql.OpenDB(c)
		tzDB.SetMaxOpenConns(1)
		tzDB.SetMaxIdleConns(1)
		tzDS := &Datasource{db: tzDB, settings: s}
		resp := runQueryJSON(ctx, tzDS, "TZ", `SELECT SESSIONTIMEZONE AS tz, TO_CHAR(CAST(TO_TIMESTAMP_TZ('2024-01-02 03:04:05 +00:00', 'YYYY-MM-DD HH24:MI:SS TZH:TZM') AS TIMESTAMP WITH LOCAL TIME ZONE), 'YYYY-MM-DD HH24:MI:SS') AS local_txt FROM dual`, "table")
		_ = tzDB.Close()
		if resp.Error != nil {
			t.Fatalf("SessionTimeZone(%s) query failed: %v", tc.zone, resp.Error)
		}
		gotLocal, ok := resp.Frames[0].Fields[1].At(0).(*string)
		if !ok || gotLocal == nil || *gotLocal != tc.wantLocalTxt {
			t.Fatalf("SessionTimeZone(%s): local_txt=%q, want %q", tc.zone, lenPtrStr(gotLocal), tc.wantLocalTxt)
		}
	}

	// 2. Query timeout / cancellation and immediate connection recovery.
	slowSQL := `SELECT SUM(SQRT(a.id + b.id + c.id + d.id)) AS work_units
		FROM (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) a
		CROSS JOIN (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) b
		CROSS JOIN (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) c
		CROSS JOIN (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) d`
	if hasSlowView {
		slowSQL = "SELECT * FROM CG_METRICS.SLOW_QUERY"
	}
	dTimeout := &Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 1, MaxRows: 100}}
	shortCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	started := time.Now()
	toResp := runQueryJSON(shortCtx, dTimeout, "TO", slowSQL, "table")
	elapsed := time.Since(started)
	if toResp.Error == nil {
		t.Fatal("slow query unexpectedly succeeded; timeout was not exercised")
	}
	msg := strings.ToLower(toResp.Error.Error())
	if !containsAny(msg, "ora-01013", "deadline exceeded", "canceled", "cancelled", "i/o timeout") {
		t.Fatalf("expected timeout/cancellation, got: %s", redactSensitiveText(msg, base, tgt.RawDSN))
	}
	if elapsed < 200*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("timeout elapsed %s, expected 200ms..10s", elapsed)
	}

	// Verify connection pool recovers cleanly after timeout/cancel.
	recResp := runQueryJSON(ctx, &Datasource{db: db, settings: base}, "REC", "SELECT 1 AS ok FROM dual", "table")
	if recResp.Error != nil || len(recResp.Frames) != 1 || recResp.Frames[0].Rows() != 1 {
		t.Fatalf("pool did not recover after query timeout: %v", recResp.Error)
	}
}

func runTCPSChecks(t *testing.T, ctx context.Context, base *models.PluginSettings, tgt integrationTarget) {
	t.Helper()
	if !tgt.TCPS.Configured {
		if isTruthyEnv(os.Getenv("CG_IT_REQUIRE_TCPS")) && tgt.Slot == normalizeTCPSVersionSlot(os.Getenv("CG_IT_TCPS_VERSION")) {
			t.Fatal("required TCPS target not configured")
		}
		t.Skip("TCPS not configured for this slot")
	}
	s := clonePluginSettings(base)
	if tgt.TCPS.RawDSN != "" {
		var err error
		s, err = parseDSNToSettings(tgt.TCPS.RawDSN)
		if err != nil {
			safeFatal(t, err, base, tgt.TCPS.RawDSN)
		}
	}
	s.Host, s.Port = tgt.TCPS.Host, tgt.TCPS.Port
	s.ConnectionType, s.ServiceName, s.SID, s.TNSDescriptor = tgt.TCPS.ConnectionType, tgt.TCPS.ServiceName, tgt.TCPS.SID, tgt.TCPS.TNSDescriptor
	s.TLSMode = "tcps"
	s.WalletPath, s.Secrets.WalletPassword = tgt.TCPS.WalletPath, tgt.TCPS.WalletPassword
	s.Secrets.TLSCACert, s.Secrets.TLSClientCert, s.Secrets.TLSClientKey = tgt.TCPS.CACert, tgt.TCPS.ClientCert, tgt.TCPS.ClientKey
	s.QueryTimeoutSeconds = 10
	open := func(t *testing.T, settings *models.PluginSettings) *sql.DB {
		t.Helper()
		c, err := integrationConnector(settings, tgt.TCPS.RawDSN)
		if err != nil {
			safeFatal(t, err, settings, tgt.TCPS.RawDSN)
		}
		db := sql.OpenDB(c)
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	assertOK := func(t *testing.T, settings *models.PluginSettings) {
		t.Helper()
		db := open(t, settings)
		if err := db.PingContext(ctx); err != nil {
			safeFatal(t, err, settings, tgt.TCPS.RawDSN)
		}
		d := &Datasource{db: db, settings: settings}
		r := runQueryJSON(ctx, d, "PROTO", "SELECT LOWER(SYS_CONTEXT('USERENV','NETWORK_PROTOCOL')) FROM dual", "table")
		if r.Error != nil || len(r.Frames) != 1 || r.Frames[0].Rows() != 1 {
			t.Fatalf("TCPS control query failed: %s", redactSensitiveText(fmt.Sprint(r.Error), settings, tgt.TCPS.RawDSN))
		}
		proto, ok := r.Frames[0].Fields[0].At(0).(*string)
		if !ok || proto == nil || *proto != "tcps" {
			t.Fatal("control connection did not use TCPS")
		}
	}
	// A verified positive control is mandatory before any negative TLS assertion.
	if !t.Run("VerifyCA", func(t *testing.T) { assertOK(t, s) }) {
		t.Fatal("valid-CA TCPS control failed; negative results would be inconclusive")
	}
	t.Run("SkipVerify", func(t *testing.T) { cp := clonePluginSettings(s); cp.TLSMode = "tcps-skip-verify"; assertOK(t, cp) })
	assertRejected := func(t *testing.T, settings *models.PluginSettings, needles ...string) {
		t.Helper()
		err := open(t, settings).PingContext(ctx)
		if err == nil {
			t.Fatal("negative TLS control unexpectedly connected")
		}
		if !containsAny(strings.ToLower(err.Error()), needles...) {
			t.Fatalf("expected TLS certificate rejection, got: %s", redactSensitiveText(err.Error(), settings, tgt.TCPS.RawDSN))
		}
	}
	t.Run("RejectWrongCA", func(t *testing.T) {
		cp := clonePluginSettings(s)
		ca, err := generateWrongCAPEM()
		if err != nil {
			t.Fatal(err)
		}
		cp.WalletPath = ""
		cp.Secrets.WalletPassword = ""
		cp.Secrets.TLSCACert = ca
		assertRejected(t, cp, "x509:", "certificate verification", "unknown authority")
	})
	t.Run("RejectHostnameMismatch", func(t *testing.T) {
		mismatchHost := strings.TrimSpace(os.Getenv("CG_IT_TCPS_MISMATCH_HOST"))
		if mismatchHost == "" && (s.Host == "127.0.0.1" || strings.EqualFold(s.Host, "localhost")) {
			// Dialing 0.0.0.0:<port> on POSIX loopback reaches 127.0.0.1:<port> while go-ora sets
			// tls.Config.ServerName="0.0.0.0" (absent from server cert IP SANs), exercising the
			// real product/driver hostname verification without any test callback override.
			mismatchHost = "0.0.0.0"
		}
		if mismatchHost == "" {
			if isTruthyEnv(os.Getenv("CG_IT_REQUIRE_TCPS")) {
				t.Fatal("CG_IT_TCPS_MISMATCH_HOST is required for non-loopback TCPS hostname mismatch test")
			}
			t.Skip("no mismatch host configured for non-loopback TCPS endpoint")
		}
		cp := clonePluginSettings(s)
		cp.Host = mismatchHost
		if cp.ConnectionType == "tns" && cp.TNSDescriptor != "" {
			cp.TNSDescriptor = strings.ReplaceAll(cp.TNSDescriptor, s.Host, mismatchHost)
		}
		assertRejected(t, cp, "certificate is valid for", "cannot validate certificate", "hostname mismatch")
	})
	if tgt.TCPS.RequireClientCert {
		t.Run("RejectMissingClientCertificate", func(t *testing.T) {
			cp := clonePluginSettings(s)
			cp.WalletPath = ""
			cp.Secrets.WalletPassword = ""
			cp.Secrets.TLSClientCert = ""
			cp.Secrets.TLSClientKey = ""
			assertRejected(t, cp, "certificate required", "bad certificate", "handshake failure", "ora-28860", "ora-29024")
		})
	}
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func verifyRequiredSeeds(t *testing.T, ctx context.Context, db *sql.DB, major int) {
	t.Helper()
	objects := [][2]string{{"CG_SALES", "CUSTOMERS"}, {"CG_HR", "EMPLOYEES"}, {"CG_METRICS", "SERVER_METRICS"}, {"CG_METRICS", "TYPE_ZOO"}}
	if major >= 21 {
		objects = append(objects, [2]string{"CG_METRICS", "MODERN_TYPES"})
	}
	for _, obj := range objects {
		if !hasTableVisible(t, ctx, db, obj[0], obj[1]) {
			t.Fatalf("required seed %s.%s not visible", obj[0], obj[1])
		}
	}
}

func TestIntegrationEnvConnectorDSNOptions(t *testing.T) {
	raw := "oracle://user:pass%40word@localhost:1521/FREEPDB1?PREFETCH_ROWS=17&TIMEOUT=42"
	s, err := parseDSNToSettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.SessionTimeZone = "+07:00"
	c, err := integrationConnector(s, raw)
	if err != nil {
		t.Fatal(err)
	}
	sc := c.(*sessionConnector)
	u, err := url.Parse(sc.dsn)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := u.User.Password()
	if pass != "pass@word" || u.Query().Get("PREFETCH_ROWS") != "17" || u.Query().Get("TIMEOUT") != "42" || sc.zone != "+07:00" {
		t.Fatal("DSN extras, credentials, or product session initialization lost")
	}
}
