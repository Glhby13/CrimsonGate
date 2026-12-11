package plugin

import (
	"fmt"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var intervalPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(ms|s|m|h|d|w|M|y)$`)

func intervalSeconds(s string) (float64, error) {
	s = strings.Trim(strings.TrimSpace(s), "'\"")
	m := intervalPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid macro interval")
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	v *= map[string]float64{"ms": .001, "s": 1, "m": 60, "h": 3600, "d": 86400, "w": 604800, "M": 2592000, "y": 31536000}[m[2]]
	if v < 1e-9 || math.IsInf(v, 0) || v > 3153600000 {
		return 0, fmt.Errorf("macro interval out of range")
	}
	return v, nil
}
func splitArgs(s string) ([]string, error) {
	var out []string
	start, depth := 0, 0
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
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("invalid macro arguments")
			}
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if depth != 0 || quote != 0 {
		return nil, fmt.Errorf("invalid macro arguments")
	}
	if strings.TrimSpace(s) != "" {
		out = append(out, strings.TrimSpace(s[start:]))
	}
	return out, nil
}

// validateMacroColumn allows SQL expressions (including quoted identifiers and
// literals), but never statement separators or comments outside quotes. Macro
// arguments are SQL fragments, not bind parameters; callers still own the SQL.
func validateMacroColumn(s string) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("macro expects a column expression")
	}
	var quote byte
	depth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0 {
			return fmt.Errorf("invalid macro column")
		}
		if quote != 0 {
			if c == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		// The macro argument parser understands doubled quotes, not Oracle's
		// alternative q-quoting. Reject it rather than validate it as a normal
		// literal and accidentally expose a delimiter/comment to Oracle.
		if (c == 'q' || c == 'Q') && i+1 < len(s) && s[i+1] == '\'' {
			return fmt.Errorf("alternative Oracle quoting is unsupported in macro columns")
		}
		if c == ';' || strings.HasPrefix(s[i:], "$__") || strings.HasPrefix(s[i:], "--") || strings.HasPrefix(s[i:], "/*") || strings.HasPrefix(s[i:], "*/") {
			return fmt.Errorf("invalid macro column")
		}
		switch c {
		case '\'', '"':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return fmt.Errorf("invalid macro column")
			}
		}
	}
	if quote != 0 || depth != 0 {
		return fmt.Errorf("invalid macro column")
	}
	return nil
}

// Numeric fields, an explicit format mask and UTC offset avoid session NLS
// date/timestamp formats and language; TO_TIMESTAMP_TZ is supported by 11g.
func timestamp(t time.Time) string {
	return "TO_TIMESTAMP_TZ('" + t.UTC().Format("2006-01-02 15:04:05.000000000") + " +00:00', 'YYYY-MM-DD HH24:MI:SS.FF9 TZH:TZM')"
}

type macroOptions struct {
	CompatTimeRangeMacro bool
}

func expandMacros(sql string, q backend.DataQuery, groupIntervals ...*time.Duration) (string, *data.FillMissing, error) {
	return expandMacrosWithOptions(sql, q, macroOptions{}, groupIntervals...)
}

func expandMacrosWithOptions(sql string, q backend.DataQuery, opts macroOptions, groupIntervals ...*time.Duration) (string, *data.FillMissing, error) {
	var out strings.Builder
	var fill *data.FillMissing
	for i := 0; i < len(sql); {
		// SQL strings, quoted identifiers and comments are opaque.
		if i+1 < len(sql) && (sql[i] == 'q' || sql[i] == 'Q') && sql[i+1] == '\'' {
			if i+2 >= len(sql) {
				return "", nil, fmt.Errorf("unterminated Oracle quoted string")
			}
			delim, width := utf8.DecodeRuneInString(sql[i+2:])
			if delim == utf8.RuneError && width == 1 {
				return "", nil, fmt.Errorf("invalid UTF-8 in Oracle quoted string delimiter")
			}
			if delim == ' ' || delim == '\t' || delim == '\n' || delim == '\r' || delim == 0 {
				return "", nil, fmt.Errorf("invalid Oracle quoted string delimiter")
			}
			end := delim
			switch delim {
			case '[':
				end = ']'
			case '{':
				end = '}'
			case '(':
				end = ')'
			case '<':
				end = '>'
			}
			closer := string(end) + "'"
			bodyStart := i + 2 + width
			j := strings.Index(sql[bodyStart:], closer)
			if j < 0 {
				return "", nil, fmt.Errorf("unterminated Oracle quoted string")
			}
			j += bodyStart + len(closer)
			out.WriteString(sql[i:j])
			i = j
			continue
		}
		if sql[i] == '\'' || sql[i] == '"' {
			start := i
			c := sql[i]
			i++
			closed := false
			for i < len(sql) {
				if sql[i] == c {
					i++
					if i < len(sql) && sql[i] == c {
						i++
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", nil, fmt.Errorf("unterminated SQL quote")
			}
			out.WriteString(sql[start:i])
			continue
		}
		if strings.HasPrefix(sql[i:], "--") {
			j := strings.IndexByte(sql[i:], '\n')
			if j < 0 {
				out.WriteString(sql[i:])
				break
			}
			out.WriteString(sql[i : i+j+1])
			i += j + 1
			continue
		}
		if strings.HasPrefix(sql[i:], "/*") {
			j := strings.Index(sql[i+2:], "*/")
			if j < 0 {
				return "", nil, fmt.Errorf("unterminated SQL comment")
			}
			j += i + 4
			out.WriteString(sql[i:j])
			i = j
			continue
		}
		if !strings.HasPrefix(sql[i:], "$__") {
			_, width := utf8.DecodeRuneInString(sql[i:])
			if width <= 0 {
				width = 1
			}
			out.WriteString(sql[i : i+width])
			i += width
			continue
		}
		start := i
		i += 3
		for i < len(sql) && ((sql[i] >= 'a' && sql[i] <= 'z') || (sql[i] >= 'A' && sql[i] <= 'Z') || sql[i] == '_') {
			i++
		}
		name := sql[start+3 : i]
		if name == "interval" || name == "interval_ms" {
			v := q.Interval
			if v <= 0 {
				v = time.Minute
			}
			if name == "interval_ms" {
				out.WriteString(strconv.FormatInt(v.Milliseconds(), 10))
			} else {
				out.WriteString(strconv.FormatFloat(v.Seconds(), 'f', -1, 64) + "s")
			}
			continue
		}
		if opts.CompatTimeRangeMacro && (name == "from" || name == "to") && (i >= len(sql) || sql[i] != '(') {
			t := q.TimeRange.From
			if name == "to" {
				t = q.TimeRange.To
			}
			ms := strconv.FormatInt(t.UnixMilli(), 10)
			out.WriteString("TO_TIMESTAMP('1970-01-01 00:00:00', 'YYYY-MM-DD HH24:MI:SS') + NUMTODSINTERVAL(" + ms + " / 1000, 'SECOND')")
			continue
		}
		if i >= len(sql) || sql[i] != '(' {
			return "", nil, fmt.Errorf("macro %s requires parentheses", name)
		}
		i++
		argStart, depth := i, 1
		var quote byte
		for i < len(sql) && depth > 0 {
			c := sql[i]
			if quote != 0 {
				if c == quote {
					if i+1 < len(sql) && sql[i+1] == quote {
						i++
					} else {
						quote = 0
					}
				}
			} else {
				// Reject SQL comments inside macro arguments before scanning parentheses
				// so a comment containing ')' cannot prematurely terminate the macro call
				// and smuggle statement separators after the remainder of the argument.
				if strings.HasPrefix(sql[i:], "--") || strings.HasPrefix(sql[i:], "/*") || strings.HasPrefix(sql[i:], "*/") {
					return "", nil, fmt.Errorf("SQL comments are unsupported in macro %s", name)
				}
				if (c == 'q' || c == 'Q') && i+1 < len(sql) && sql[i+1] == '\'' {
					return "", nil, fmt.Errorf("alternative Oracle quoting is unsupported in macro %s", name)
				}
				switch c {
				case '\'', '"':
					quote = c
				case '(':
					depth++
				case ')':
					depth--
				}
			}
			i++
		}
		if depth != 0 {
			return "", nil, fmt.Errorf("unclosed macro %s", name)
		}
		args, err := splitArgs(sql[argStart : i-1])
		if err != nil {
			return "", nil, err
		}
		from, to := q.TimeRange.From, q.TimeRange.To
		var result string
		switch name {
		case "timeFrom", "timeTo", "unixEpochFrom", "unixEpochTo", "unixEpochNanoFrom", "unixEpochNanoTo":
			if len(args) != 0 {
				return "", nil, fmt.Errorf("%s expects no arguments", name)
			}
			t := from
			if strings.HasSuffix(name, "To") {
				t = to
			}
			switch {
			case strings.HasPrefix(name, "unixEpochNano"):
				result = strconv.FormatInt(t.UnixNano(), 10)
			case strings.HasPrefix(name, "unixEpoch"):
				result = strconv.FormatInt(t.Unix(), 10)
			default:
				result = timestamp(t)
			}
		case "timeFilter", "unixEpochFilter", "unixEpochNanoFilter":
			if len(args) != 1 || args[0] == "" {
				return "", nil, fmt.Errorf("%s expects a column", name)
			}
			if err := validateMacroColumn(args[0]); err != nil {
				return "", nil, err
			}
			lo, hi := timestamp(from), timestamp(to)
			if name == "unixEpochFilter" {
				lo = strconv.FormatInt(from.Unix(), 10)
				hi = strconv.FormatInt(to.Unix(), 10)
			}
			if name == "unixEpochNanoFilter" {
				lo = strconv.FormatInt(from.UnixNano(), 10)
				hi = strconv.FormatInt(to.UnixNano(), 10)
			}
			result = "(" + args[0] + " BETWEEN " + lo + " AND " + hi + ")"
		case "timeGroup", "timeGroupAlias", "unixEpochGroup", "unixEpochGroupAlias":
			if len(args) < 2 || len(args) > 3 || args[0] == "" {
				return "", nil, fmt.Errorf("%s expects column, interval and optional fill", name)
			}
			if err := validateMacroColumn(args[0]); err != nil {
				return "", nil, err
			}
			intervalArg := strings.Trim(strings.TrimSpace(args[1]), "\"'")
			if intervalArg == "$__interval" {
				v := q.Interval
				if v <= 0 {
					v = time.Minute
				}
				intervalArg = strconv.FormatFloat(v.Seconds(), 'f', -1, 64) + "s"
			}
			sec, err := intervalSeconds(intervalArg)
			if err != nil {
				return "", nil, err
			}
			for _, ptr := range groupIntervals {
				if ptr != nil {
					*ptr = time.Duration(sec * float64(time.Second))
				}
			}
			n := strconv.FormatFloat(sec, 'f', -1, 64)
			if len(args) == 3 {
				f := strings.TrimSpace(args[2])
				switch strings.ToLower(f) {
				case "null":
					fill = &data.FillMissing{Mode: data.FillModeNull}
				case "previous":
					fill = &data.FillMissing{Mode: data.FillModePrevious}
				default:
					v, e := strconv.ParseFloat(f, 64)
					if e != nil || math.IsNaN(v) || math.IsInf(v, 0) {
						return "", nil, fmt.Errorf("invalid macro fill")
					}
					fill = &data.FillMissing{Mode: data.FillModeValue, Value: v}
				}
			}
			epoch := "(" + args[0] + ")"
			if strings.HasPrefix(name, "time") {
				delta := "(SYS_EXTRACT_UTC(CAST(" + args[0] + " AS TIMESTAMP WITH TIME ZONE)) - TIMESTAMP '1970-01-01 00:00:00')"
				epoch = "(EXTRACT(DAY FROM " + delta + ") * 86400 + EXTRACT(HOUR FROM " + delta + ") * 3600 + EXTRACT(MINUTE FROM " + delta + ") * 60 + EXTRACT(SECOND FROM " + delta + "))"
			}
			result = "FLOOR(" + epoch + " / " + n + ") * " + n
			if strings.HasPrefix(name, "time") {
				result = "(" + timestamp(time.Unix(0, 0)) + " + NUMTODSINTERVAL(" + result + ", 'SECOND'))"
			}
			if strings.HasSuffix(name, "Alias") {
				result += " AS \"time\""
			}
		default:
			return "", nil, fmt.Errorf("unsupported macro %s", name)
		}
		out.WriteString(result)
	}
	return strings.TrimSuffix(strings.TrimSpace(out.String()), ";"), fill, nil
}
