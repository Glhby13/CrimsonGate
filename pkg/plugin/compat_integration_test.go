//go:build integration

package plugin

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func TestOracleIntegrationCompatAndSafety(t *testing.T) {
	targets := loadIntegrationTargets(os.Getenv)
	ran := 0
	for _, tgt := range targets {
		if !tgt.Configured {
			continue
		}
		ran++
		tgt := tgt
		t.Run(tgt.Slot, func(t *testing.T) {
			db, s, err := openIntegrationDB(tgt)
			if err != nil {
				safeFatal(t, err, s, tgt.RawDSN)
			}
			defer func() { _ = db.Close() }()
			s.MaxOpenConns = 10
			s.MaxIdleConns = 4
			configurePool(db, s)

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			// 1. Big-number precision preservation in default typed mode.
			dsTyped := &Datasource{db: db, settings: s}
			resp := runQueryJSON(ctx, dsTyped, "A", `SELECT 42 AS "SMALL_N", 123.45 AS "DEC_N", 9007199254740993 AS "GT_2_53", 9223372036854775807 AS "INT64_MAX", 12345678901234567890 AS "NUM20", 12345678901234567890123456789012345678 AS "NUM38" FROM dual`, "table")
			if resp.Error != nil {
				t.Fatalf("big-number query failed: %v", resp.Error)
			}
			f := resp.Frames[0]
			if f.Name != "A" {
				t.Errorf("default frame name = %q, want A", f.Name)
			}
			if f.Fields[0].Type() != data.FieldTypeNullableFloat64 && f.Fields[0].Type() != data.FieldTypeNullableInt64 {
				t.Errorf("SMALL_N expected numeric, got %s", f.Fields[0].Type())
			}
			if f.Fields[1].Type() != data.FieldTypeNullableFloat64 {
				t.Errorf("DEC_N expected float64, got %s", f.Fields[1].Type())
			}
			wantBig := map[int]string{
				2: "9007199254740993",
				3: "9223372036854775807",
				4: "12345678901234567890",
				5: "12345678901234567890123456789012345678",
			}
			for idx, want := range wantBig {
				if f.Fields[idx].Type() != data.FieldTypeNullableString {
					t.Errorf("field %s expected promoted string, got %s", f.Fields[idx].Name, f.Fields[idx].Type())
					continue
				}
				got := *f.Fields[idx].At(0).(*string)
				if got != want {
					t.Errorf("field %s = %q, want %q", f.Fields[idx].Name, got, want)
				}
			}

			// 2. Read-only SQL guard rejects DML/PLSQL/FOR UPDATE before hitting Oracle.
			for _, badSQL := range []string{"DELETE FROM cg_nonexistent_xyz", "BEGIN NULL; END;", "SELECT 1 FROM dual FOR UPDATE"} {
				r := runQueryJSON(ctx, dsTyped, "R", badSQL, "table")
				if r.Error == nil || !strings.Contains(r.Error.Error(), "read-only mode") {
					t.Errorf("expected read-only guard rejection for %q, got %v", badSQL, r.Error)
				}
			}

			// 2b. Repeating decimals & unrounded ratios stay numeric in table and time_series.
			rDec := runQueryJSON(ctx, dsTyped, "D", `SELECT TO_DATE('2026-12-01 08:00:00','YYYY-MM-DD HH24:MI:SS') + LEVEL/24 AS "time", 100 * LEVEL / 3 AS "RATIO" FROM dual CONNECT BY LEVEL <= 3`, "time_series")
			if rDec.Error != nil {
				t.Fatalf("time_series with repeating decimal failed: %v", rDec.Error)
			}
			if len(rDec.Frames) == 0 || rDec.Frames[0].Fields[1].Type() != data.FieldTypeNullableFloat64 {
				t.Errorf("expected repeating decimal time_series field to stay float64")
			}

			// 3. Naive DATE timezone reinterpretation (+07:00) without shifting TSTZ.
			locWIB, err := models.ParseTimeZone("Asia/Jakarta")
			if err != nil {
				t.Fatalf("ParseTimeZone: %v", err)
			}
			dsWIB := &Datasource{db: db, settings: s, naiveLoc: locWIB}
			rTZ := runQueryJSON(ctx, dsWIB, "T", `SELECT TO_DATE('2026-12-01 10:30:00','YYYY-MM-DD HH24:MI:SS') AS "DT_NAIVE", TO_TIMESTAMP_TZ('2026-12-01 10:30:00 +07:00','YYYY-MM-DD HH24:MI:SS TZH:TZM') AS "TSTZ_WIB" FROM dual`, "table")
			if rTZ.Error != nil {
				t.Fatalf("naive TZ query failed: %v", rTZ.Error)
			}
			dtNaive := *rTZ.Frames[0].Fields[0].At(0).(*time.Time)
			dtTSTZ := *rTZ.Frames[0].Fields[1].At(0).(*time.Time)
			if !dtNaive.Equal(dtTSTZ) {
				t.Errorf("expected naive DATE in Asia/Jakarta (%v) to equal TSTZ +07:00 (%v)", dtNaive.UTC(), dtTSTZ.UTC())
			}

			// 4. Compatibility mode: outputMode=string, frameNameMode=response, compatTimeRangeMacro=true, o_sql fallback.
			sCompat := clonePluginSettings(s)
			sCompat.OutputMode = "string"
			sCompat.FrameNameMode = "response"
			sCompat.CompatTimeRangeMacro = true
			dsCompat := &Datasource{db: db, settings: sCompat}
			rawJSON, _ := json.Marshal(map[string]any{
				"o_sql": `SELECT 'ok' AS "S", CAST(NULL AS VARCHAR2(10)) AS "N", TO_CHAR($__from,'YYYY-MM-DD') AS "F" FROM dual`,
			})
			rCompat := dsCompat.query(ctx, backend.DataQuery{
				RefID: "C",
				JSON:  rawJSON,
				TimeRange: backend.TimeRange{
					From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
					To:   time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC),
				},
			})
			if rCompat.Error != nil {
				t.Fatalf("compat query failed: %v", rCompat.Error)
			}
			cf := rCompat.Frames[0]
			if cf.Name != "response" || cf.RefID != "C" {
				t.Errorf("compat frame name=%q refId=%q, want response/C", cf.Name, cf.RefID)
			}
			if got := *cf.Fields[1].At(0).(*string); got != "(null)" {
				t.Errorf("compat NULL = %q, want (null)", got)
			}
			if got := *cf.Fields[2].At(0).(*string); got != "2026-12-01" {
				t.Errorf("compat $__from = %q, want 2026-12-01", got)
			}

			// 5. Concurrent 30-query pool check under -race.
			var wg sync.WaitGroup
			errCh := make(chan error, 30)
			for i := 0; i < 30; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					r := runQueryJSON(ctx, dsTyped, "P", "SELECT LEVEL AS N FROM dual CONNECT BY LEVEL <= 100", "table")
					if r.Error != nil {
						errCh <- r.Error
						return
					}
					if len(r.Frames) == 0 || r.Frames[0].Rows() != 100 {
						errCh <- backend.DownstreamError(context.DeadlineExceeded)
					}
				}()
			}
			wg.Wait()
			close(errCh)
			for e := range errCh {
				t.Errorf("concurrent query error: %v", e)
			}
		})
	}
	if ran == 0 {
		t.Skip("no Oracle integration targets configured")
	}
}
