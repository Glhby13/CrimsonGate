package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	goora "github.com/sijms/go-ora/v2"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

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

// Set CRIMSONGATE_TEST_DSNS to semicolon-separated go-ora URLs. Never log URLs.
func TestOracleIntegration(t *testing.T) {
	env := os.Getenv("CRIMSONGATE_TEST_DSNS")
	if env == "" {
		t.Skip("CRIMSONGATE_TEST_DSNS is unset")
	}
	for i, dsn := range strings.Split(env, ";") {
		if strings.TrimSpace(dsn) == "" {
			continue
		}
		t.Run(string(rune('A'+i)), func(t *testing.T) {
			db := sql.OpenDB(goora.NewConnector(withMaxJSONBytes(dsn, maxCellBytes+1)))
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(1)
			defer func() { _ = db.Close() }()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if e := db.PingContext(ctx); e != nil {
				t.Fatal(safeError(e))
			}
			d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 10, MaxRows: 10000}}
			ver, e := d.version(ctx)
			if e != nil {
				t.Fatal(safeError(e))
			}
			for _, format := range []string{"table", "time_series"} {
				r := d.query(ctx, backend.DataQuery{RefID: "A", JSON: []byte(`{"rawSql":"SELECT ts AS \"time\", host, cpu, mem FROM CG_METRICS.SERVER_METRICS ORDER BY ts", "format":"` + format + `"}`)})
				if r.Error != nil {
					t.Fatal(r.Error)
				}
				if len(r.Frames) != 1 || r.Frames[0].Rows() == 0 {
					t.Fatal("expected seeded metrics")
				}
			}
			if major, err := strconv.Atoi(strings.Split(ver, ".")[0]); err == nil && major >= 23 {
				// Verify >32 KiB native JSON does not silently truncate and decodes as valid UTF-8 JSON.
				parts := make([]string, 10)
				for j := range parts {
					parts[j] = "TO_CLOB(RPAD('a', 4000, 'b'))"
				}
				bigSQL := "SELECT JSON_OBJECT('pad' VALUE " + strings.Join(parts, " || ") + " RETURNING JSON) AS j, CAST(NULL AS JSON) AS jn FROM dual"
				qPayload, _ := json.Marshal(map[string]string{"rawSql": bigSQL, "format": "table"})
				r := d.query(ctx, backend.DataQuery{RefID: "B", JSON: qPayload})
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
				var visible int
				if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM all_tables WHERE owner='CG_METRICS' AND table_name='MODERN_TYPES'").Scan(&visible); err == nil && visible > 0 {
					r2 := d.query(ctx, backend.DataQuery{RefID: "C", JSON: []byte(`{"rawSql":"SELECT id, bool_value, json_value FROM CG_METRICS.MODERN_TYPES ORDER BY id","format":"table"}`)})
					if r2.Error != nil {
						t.Fatal(r2.Error)
					}
					if len(r2.Frames) != 1 || r2.Frames[0].Rows() != 2 {
						t.Fatal("expected 2 rows in MODERN_TYPES")
					}
					j0, ok := r2.Frames[0].Fields[2].At(0).(*string)
					if !ok || j0 == nil || *j0 != `{"language":"id","message":"Selamat pagi"}` {
						t.Fatalf("unexpected MODERN_TYPES json_value row 0: %v", j0)
					}
					if !r2.Frames[0].Fields[2].NilAt(1) {
						t.Fatal("expected MODERN_TYPES json_value row 1 to be nil")
					}
				}
				// Verify >=20 MiB native JSON (~21 MiB generated server-side) stays well under
				// allocation budget (<8 MiB delta), emits a truncation notice, and leaves the
				// same physical connection healthy for subsequent queries.
				var sidBefore string
				if err := db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','SID') FROM dual").Scan(&sidBefore); err != nil {
					t.Fatal(safeError(err))
				}
				hugeSQL := "SELECT JSON_ARRAYAGG(RPAD('x', 4000, 'y') RETURNING JSON) AS j FROM (SELECT LEVEL FROM dual CONNECT BY LEVEL <= 5500)"
				hugePayload, _ := json.Marshal(map[string]string{"rawSql": hugeSQL, "format": "table"})
				dHuge := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 30, MaxRows: 10000}}
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				r3 := dHuge.query(ctx, backend.DataQuery{RefID: "D", JSON: hugePayload})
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
				// Reuse the exact same physical connection (MaxOpenConns=1, MaxIdleConns=1).
				var metricCount int
				if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM CG_METRICS.SERVER_METRICS").Scan(&metricCount); err != nil {
					t.Fatalf("follow-up query on reused connection failed: %s", safeError(err))
				}
				if metricCount == 0 {
					t.Fatal("expected seeded rows from follow-up query")
				}
				var sidAfter string
				if err := db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV','SID') FROM dual").Scan(&sidAfter); err != nil {
					t.Fatal(safeError(err))
				}
				if sidAfter != sidBefore {
					t.Fatalf("expected same physical session SID=%s, got %s", sidBefore, sidAfter)
				}
			}
		})
	}
}
