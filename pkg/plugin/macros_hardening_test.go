package plugin

import (
	"strings"
	"testing"
	"time"
)

func TestMacroRejectsUnsafeArguments(t *testing.T) {
	for _, col := range []string{"ts;DELETE FROM x", "ts--comment", "ts/*comment*/", "ts*/", "ts\x00", "$__", "$__timeFrom()", "q''", "Q'[text]'"} {
		for _, name := range []string{"timeFilter", "unixEpochFilter", "unixEpochNanoFilter", "timeGroup", "timeGroupAlias", "unixEpochGroup", "unixEpochGroupAlias"} {
			args := col
			if strings.Contains(name, "Group") {
				args += ",'5m',0"
			}
			if out, _, err := expandMacros("$__"+name+"("+args+")", macroTestQuery()); err == nil {
				t.Fatalf("accepted %s: %q", name, out)
			}
		}
	}
	for _, interval := range []string{"'1m;DELETE FROM x'", "'1m--'", "'1m'' OR ''1''=''1'", "'0.0000000001s'", "'0s'"} {
		if _, _, err := expandMacros("$__timeGroup(ts,"+interval+")", macroTestQuery()); err == nil {
			t.Errorf("accepted interval %q", interval)
		}
	}
	for _, sql := range []string{"SELECT 'unterminated", `SELECT "unterminated`, "SELECT 'it''s"} {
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
