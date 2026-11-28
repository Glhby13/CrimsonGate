package plugin

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestMacroRejectsUnsafeArguments(t *testing.T) {
	for _, col := range []string{
		"ts;DELETE FROM x",
		"ts--comment",
		"ts/*comment*/",
		"ts*/",
		"ts\x00",
		"$__",
		"$__timeFrom()",
		"q''",
		"Q'[text]'",
		"q'§text§'",
		"TRUNC(ts /* ); DROP TABLE x -- */)",
		"COALESCE(ts, -- )\n ts2)",
		"TRUNC(ts",
		"TRUNC(COALESCE(ts, ts2)",
		"COALESCE(ts;DELETE FROM x, ts2)",
		"NVL($__timeFrom(), ts)",
		"NVL(q'[x]', ts)",
	} {
		for _, name := range []string{"timeFilter", "unixEpochFilter", "unixEpochNanoFilter", "timeGroup", "timeGroupAlias", "unixEpochGroup", "unixEpochGroupAlias"} {
			args := col
			if strings.Contains(name, "Group") {
				args += ",'5m',0"
			}
			if out, _, err := expandMacros("$__"+name+"("+args+")", macroTestQuery()); err == nil {
				t.Fatalf("accepted %s(%s): %q", name, col, out)
			}
		}
	}
	// Direct validation of unbalanced parentheses inside validateMacroColumn and splitArgs.
	for _, badCol := range []string{"ts)", "TRUNC(ts", "COALESCE(a, b))", "((a)"} {
		if err := validateMacroColumn(badCol); err == nil {
			t.Fatalf("validateMacroColumn accepted unbalanced parens %q", badCol)
		}
	}
	// Comment-smuggling across the outer macro closing parenthesis must never bypass validation.
	for _, smuggled := range []string{
		"SELECT * FROM t WHERE $__timeFilter(ts /* ) ; DROP TABLE x -- */ )",
		"SELECT * FROM t WHERE $__timeFilter(ts -- )\n; DROP TABLE x)",
		"SELECT * FROM t WHERE $__timeFilter(q'[) ; DROP TABLE x]' )",
		"SELECT * FROM t WHERE $__timeFilter(TRUNC(created_at)",
		"SELECT * FROM t WHERE $__timeGroup(CAST(ts AS TIMESTAMP, 5m)",
	} {
		if out, _, err := expandMacros(smuggled, macroTestQuery()); err == nil {
			t.Fatalf("accepted smuggled/unbalanced macro %q -> %q", smuggled, out)
		}
	}
	for _, interval := range []string{"'1m;DELETE FROM x'", "'1m--'", "'1m'' OR ''1''=''1'", "'0.0000000001s'", "'0s'"} {
		if _, _, err := expandMacros("$__timeGroup(ts,"+interval+")", macroTestQuery()); err == nil {
			t.Errorf("accepted interval %q", interval)
		}
	}
	for _, sql := range []string{
		"SELECT 'unterminated",
		`SELECT "unterminated`,
		"SELECT 'it''s",
		"SELECT q'§unterminated FROM dual",
		"SELECT q'—unterminated' FROM dual",
		"SELECT q'\xffabc\xff' FROM dual",
		"SELECT q' abc ' FROM dual",
		"SELECT q'\nabc\n' FROM dual",
		"SELECT q'\x00abc\x00' FROM dual",
		"SELECT q'",
	} {
		if _, _, err := expandMacros(sql, macroTestQuery()); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}

func TestMacroDatetimeExplicitFormats(t *testing.T) {
	q := macroTestQuery()
	const mask = "'YYYY-MM-DD HH24:MI:SS.FF9 TZH:TZM'"
	for _, macro := range []string{"timeFrom()", "timeTo()", "timeFilter(ts)", "timeGroup(ts,'5m')", "timeGroupAlias(ts,'0.001s',0)"} {
		sql, _, err := expandMacros("$__"+macro, q)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(sql, "TO_TIMESTAMP_TZ(") != strings.Count(sql, mask) || !strings.Contains(sql, mask) {
			t.Fatalf("implicit datetime conversion: %s", sql)
		}
		if strings.Contains(sql, "TO_DATE(") || strings.Contains(sql, "TO_TIMESTAMP(") {
			t.Fatalf("unexpected implicit conversion: %s", sql)
		}
		if strings.Contains(macro, "Group") && !strings.Contains(sql, "TIMESTAMP '1970-01-01 00:00:00'") {
			t.Fatalf("missing ANSI epoch: %s", sql)
		}
	}
	from, _, _ := expandMacros("$__timeFrom()", q)
	if !strings.Contains(from, "2025-06-01 05:34:56.123456789 +00:00") {
		t.Fatalf("UTC/nanoseconds lost: %s", from)
	}
	for _, macro := range []string{"unixEpochFrom()", "unixEpochTo()", "unixEpochNanoFrom()", "unixEpochNanoTo()", "unixEpochFilter(ep)", "unixEpochNanoFilter(ep)", "unixEpochGroup(ep,'5m')"} {
		sql, _, err := expandMacros("$__"+macro, q)
		if err != nil || strings.ContainsAny(sql, "'\"") || strings.Contains(sql, "TO_") {
			t.Fatalf("epoch must remain numeric: %s: %v", sql, err)
		}
	}
	// Smallest supported interval must still form a nonzero Go fill duration.
	var interval time.Duration
	if _, _, err := expandMacros("$__timeGroup(ts,'0.000000001s')", q, &interval); err != nil || interval != time.Nanosecond {
		t.Fatalf("1ns: %v %v", interval, err)
	}
}

func TestMacroAcceptsLegitimateQuotingAndComments(t *testing.T) {
	for _, sql := range []string{
		"SELECT q'[it's]' AS a FROM t WHERE $__timeFilter(ts)",
		"SELECT Q'{it's}' AS a FROM t WHERE $__timeFilter(ts)",
		"SELECT 'it''s' AS a FROM t -- don't\nWHERE $__timeFilter(ts)",
		"SELECT /* don't $__timeFilter(x) */ a FROM t WHERE $__timeFilter(t.\"Created At\")",
		"SELECT $__timeGroup(CAST(ts AS DATE), '5m', previous) FROM s.t WHERE $__timeFilter(s.t.ts)",
	} {
		out, _, err := expandMacros(sql, macroTestQuery())
		if err != nil {
			t.Fatalf("rejected legitimate SQL %q: %v", sql, err)
		}
		if strings.Contains(out, "$__timeFilter(ts)") || strings.Contains(out, "$__timeGroup(") {
			t.Fatalf("macro not expanded in %q: %q", sql, out)
		}
	}
	if _, _, err := expandMacros("SELECT 1 FROM t WHERE $__timeFilter(\"ts\x00\")", macroTestQuery()); err == nil {
		t.Fatal("accepted quoted NUL in macro column")
	}
}

func TestMacroBalancedNestedParentheses(t *testing.T) {
	q := macroTestQuery()
	cases := []struct {
		name         string
		sql          string
		wantContains string
	}{
		{
			name:         "timeFilter TRUNC",
			sql:          "SELECT * FROM t WHERE $__timeFilter(TRUNC(created_at))",
			wantContains: "(TRUNC(created_at) BETWEEN TO_TIMESTAMP_TZ(",
		},
		{
			name:         "timeFilter COALESCE with comma",
			sql:          "SELECT * FROM t WHERE $__timeFilter(COALESCE(ts1, ts2))",
			wantContains: "(COALESCE(ts1, ts2) BETWEEN TO_TIMESTAMP_TZ(",
		},
		{
			name:         "unixEpochFilter NVL",
			sql:          "SELECT * FROM t WHERE $__unixEpochFilter(NVL(ts, 0))",
			wantContains: "(NVL(ts, 0) BETWEEN ",
		},
		{
			name:         "unixEpochNanoFilter deeply nested",
			sql:          "SELECT * FROM t WHERE $__unixEpochNanoFilter(COALESCE(NVL(ts1, ts2), 0))",
			wantContains: "(COALESCE(NVL(ts1, ts2), 0) BETWEEN ",
		},
		{
			name:         "timeGroup CAST AS TIMESTAMP",
			sql:          "SELECT $__timeGroup(CAST(ts AS TIMESTAMP), 5m) FROM t",
			wantContains: "CAST(CAST(ts AS TIMESTAMP) AS TIMESTAMP WITH TIME ZONE)",
		},
		{
			name:         "timeGroupAlias nested functions and quoted parens",
			sql:          `SELECT $__timeGroupAlias(COALESCE(TRUNC("a(b)"), TO_DATE('2025-01-01', 'YYYY-MM-DD')), 5m, 0) FROM t`,
			wantContains: `CAST(COALESCE(TRUNC("a(b)"), TO_DATE('2025-01-01', 'YYYY-MM-DD')) AS TIMESTAMP WITH TIME ZONE)`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := expandMacros(tc.sql, q)
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.sql, err)
			}
			if !strings.Contains(out, tc.wantContains) {
				t.Fatalf("got %q, want substring %q", out, tc.wantContains)
			}
			if strings.Contains(out, "$__") {
				t.Fatalf("unexpanded macro remained in %q", out)
			}
		})
	}
}

func TestMacroMultibyteOracleQQuotes(t *testing.T) {
	q := macroTestQuery()
	// Note: '§' is U+00A7 (C2 A7) and '£' is U+00A3 (C2 A3), sharing leading byte 0xC2.
	// Similarly '—' (E2 80 94) and '–' (E2 80 93) share 0xE2 0x80.
	cases := []struct {
		name        string
		sql         string
		wantLiteral string
	}{
		{
			name:        "2-byte UTF-8 section sign delimiter with decoy sharing lead byte",
			sql:         "SELECT q'§price £' and $__timeFrom() inside§' AS lbl FROM t WHERE $__timeFilter(TRUNC(created_at))",
			wantLiteral: "q'§price £' and $__timeFrom() inside§'",
		},
		{
			name:        "3-byte UTF-8 em-dash delimiter with en-dash decoy",
			sql:         "SELECT Q'—dash –' and $__bad() inside—' AS lbl FROM t WHERE $__unixEpochFilter(NVL(ts, 0))",
			wantLiteral: "Q'—dash –' and $__bad() inside—'",
		},
		{
			name:        "4-byte UTF-8 emoji delimiter",
			sql:         "SELECT q'🚀launch ';$__timeTo()🚀' AS lbl FROM t WHERE $__timeFilter(COALESCE(ts1, ts2))",
			wantLiteral: "q'🚀launch ';$__timeTo()🚀'",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := expandMacros(tc.sql, q)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !utf8.ValidString(out) {
				t.Fatalf("output is not valid UTF-8: %q", out)
			}
			if !strings.Contains(out, tc.wantLiteral) {
				t.Fatalf("opaque q-quote literal corrupted: got %q, want %q", out, tc.wantLiteral)
			}
			if strings.Contains(out, "$__timeFilter") || strings.Contains(out, "$__unixEpochFilter") {
				t.Fatalf("trailing filter macro was not expanded: %q", out)
			}
		})
	}

	// Decoy sharing leading UTF-8 byte without matching full closing delimiter must fail as unterminated.
	for _, badSQL := range []string{
		"SELECT q'§only pound £' FROM dual",
		"SELECT q'—only en-dash –' FROM dual",
	} {
		if out, _, err := expandMacros(badSQL, q); err == nil {
			t.Fatalf("byte-split false close accepted %q -> %q", badSQL, out)
		}
	}
}
