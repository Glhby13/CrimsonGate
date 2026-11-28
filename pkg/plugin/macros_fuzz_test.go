package plugin

import (
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

func macroTestQuery() backend.DataQuery {
	return backend.DataQuery{Interval: time.Minute, TimeRange: backend.TimeRange{
		From: time.Date(2025, 6, 1, 12, 34, 56, 123456789, time.FixedZone("offset", 7*3600)),
		To:   time.Date(2025, 6, 2, 12, 34, 56, 987654321, time.UTC),
	}}
}

// Arbitrary SQL probes the scanner, including opaque Oracle strings/comments,
// malformed parentheses, unknown macros, binary input and all supported macros.
func FuzzMacroExpansion(f *testing.F) {
	for _, s := range []string{
		"", "SELECT $__timeFrom(), $__timeTo() FROM dual", "$__interval $__interval_ms",
		"$__timeFilter(ts)", "$__timeFilter(TRUNC(created_at))", "$__timeFilter(COALESCE(ts1, ts2))",
		"$__unixEpochFilter(t.ep)", "$__unixEpochFilter(NVL(ts, 0))", "$__unixEpochNanoFilter(ep)",
		"$__unixEpochFrom() $__unixEpochTo() $__unixEpochNanoFrom() $__unixEpochNanoTo()",
		"$__timeGroup(ts,'5m',null)", "$__timeGroup(CAST(ts AS TIMESTAMP), 5m)",
		"$__timeGroupAlias(COALESCE(ts,ts2),'1h',previous)",
		"$__unixEpochGroup(ep,'1ms',0)", "$__unixEpochGroupAlias(ep,$__interval,-1.5)",
		`SELECT q'[it's $__timeFrom()]', q'§£' $__timeTo()§', Q'—–' $__bad()—', "a""b", 'it''s' /* $__bad() */ -- '
 FROM dual`,
		"q'", "q'[", "q'§", "q'—", "q'🚀", "q'\xffa\xff'", "'", `"`,
		"$__timeFilter(ts /* ) ; DROP TABLE x */ )", "$__timeGroup(ts,'1m)", "$__bad()", "$__unixEpochFilter($__)", "\x00\xff",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, _, err := expandMacros(s, macroTestQuery())
		if err != nil {
			return
		}
		if utf8.ValidString(s) && !utf8.ValidString(out) {
			t.Fatalf("expansion corrupted valid UTF-8: %q -> %q", s, out)
		}
		// Successful output must remain lexically accepted on a second pass. In
		// particular expansion must not introduce unterminated strings/comments.
		if _, _, err := expandMacros(out, macroTestQuery()); err != nil {
			t.Fatalf("expansion introduced invalid SQL quoting: %q -> %q: %v", s, out, err)
		}
	})
}

func FuzzMacroArguments(f *testing.F) {
	for _, args := range [][3]string{
		{"ts", "5m", "null"}, {`t."Order Date"`, "1h", "previous"},
		{`"My""Ts"`, "1ms", "0"}, {"COALESCE(ts,ts2)", "$__interval", "-1.5"},
		{"TRUNC(created_at)", "5m", "null"}, {"NVL(ts, 0)", "5m", "0"},
		{"CAST(ts AS TIMESTAMP)", "5m", "previous"}, {"COALESCE(NVL(ts1, ts2), ts3)", "1m", "0"},
		{"ts;DELETE FROM x", "5m", "0"}, {"ts--comment", "5m", "0"},
		{"ts/*comment*/", "5m", "0"}, {"TRUNC(ts /* ) */)", "5m", "0"},
		{"ts", "1m';DROP TABLE x--", "0"},
		{"-''-", "5m", "0"}, {"q''", "5m", "0"}, {"q'§x§'", "5m", "0"},
		{"ts", "0.0000000001s", "NaN"}, {"ts", "1e999h", "Inf"},
		{`"semi;--safe"`, "5m", "0"}, {"TIMESTAMP '2025-01-01 00:00:00'", "5m", "0"},
	} {
		f.Add(args[0], args[1], args[2])
	}
	f.Fuzz(func(t *testing.T, column, interval, fill string) {
		// Keep each fuzzed argument inside its macro boundary; arbitrary malformed
		// whole-SQL combinations are covered by FuzzMacroExpansion.
		cols, err := splitArgs(column)
		if err != nil || len(cols) != 1 {
			return
		}
		ints, err := splitArgs(interval)
		if err != nil || len(ints) != 1 {
			return
		}
		fills, err := splitArgs(fill)
		if err != nil || len(fills) != 1 {
			return
		}
		for _, name := range []string{"timeFilter", "unixEpochFilter", "unixEpochNanoFilter", "timeGroup", "timeGroupAlias", "unixEpochGroup", "unixEpochGroupAlias"} {
			args := column
			if strings.Contains(name, "Group") {
				args += "," + interval + "," + fill
			}
			sql := "$__" + name + "(" + args + ")"
			var duration time.Duration
			out, missing, err := expandMacros(sql, macroTestQuery(), &duration)
			if err != nil {
				continue
			}
			if _, _, err := expandMacros(out, macroTestQuery()); err != nil {
				t.Fatalf("invalid generated quotes: %q: %v", out, err)
			}
			// Separators/comments must never escape an argument. Replace quoted tokens
			// before checking so legitimate quoted identifiers and literals remain valid.
			unquoted := stripMacroTestQuotes(column)
			if strings.ContainsAny(unquoted, ";\x00") || strings.Contains(unquoted, "--") || strings.Contains(unquoted, "/*") || strings.Contains(unquoted, "*/") {
				t.Fatalf("accepted unsafe column %q in %s", column, name)
			}
			if strings.Contains(name, "Group") {
				if duration <= 0 {
					t.Fatalf("nonpositive bucket duration for %q", sql)
				}
				if missing == nil || math.IsNaN(missing.Value) || math.IsInf(missing.Value, 0) {
					t.Fatalf("invalid fill for %q", sql)
				}
			}
		}
	})
}

func stripMacroTestQuotes(s string) string {
	var out strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
		} else if c == '\'' || c == '"' {
			out.WriteByte(' ') // Preserve token boundaries on either side of a quote.
			quote = c
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}
