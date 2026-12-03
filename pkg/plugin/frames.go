package plugin

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	goora "github.com/sijms/go-ora/v2"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxCellBytes = 1024 * 1024
	// maxFrameBytes bounds the text retained for one frame across all cells.
	maxFrameBytes   = 64 * 1024 * 1024
	truncatedSuffix = "…[truncated]"
	// maxSafeFloat64Int is 2^53 - 1 (9007199254740991), the largest integer
	// representable without precision loss in IEEE-754 float64 / JS Number.
	maxSafeFloat64Int = int64(1<<53 - 1)
)

type frameOptions struct {
	OutputMode    string
	FrameNameMode string
	NaiveLoc      *time.Location
}

func isNaiveTimeType(dbType string) bool {
	u := strings.ToUpper(dbType)
	if strings.Contains(u, "ZONE") || strings.Contains(u, "TZ") {
		return false
	}
	return u == "DATE" || u == "TIMESTAMP" || strings.HasPrefix(u, "TIMESTAMP(")
}

func reinterpretNaiveTime(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		return t
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
}

func normalizeDecimalString(s string) string {
	s = strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	if hasDot {
		fracPart = strings.TrimRight(fracPart, "0")
	}
	if intPart == "0" && fracPart == "" {
		return "0"
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(intPart)
	if fracPart != "" {
		b.WriteByte('.')
		b.WriteString(fracPart)
	}
	return b.String()
}

// isFloat64Exact reports whether a decimal numeric string can be stored as a
// float64 (and transmitted via JSON to JS) without losing any significant digit.
func isFloat64Exact(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	if !strings.ContainsAny(raw, ".eE") {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return false
		}
		return n >= -maxSafeFloat64Int && n <= maxSafeFloat64Int
	}
	if strings.ContainsAny(raw, "eE") {
		return true
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return false
	}
	rt := strconv.FormatFloat(f, 'f', -1, 64)
	return normalizeDecimalString(raw) == normalizeDecimalString(rt)
}

func promoteNumericFieldToString(f *data.Field) *data.Field {
	n := f.Len()
	out := make([]*string, n)
	for i := 0; i < n; i++ {
		if f.NilAt(i) {
			continue
		}
		var s string
		switch x := f.At(i).(type) {
		case *int64:
			s = strconv.FormatInt(*x, 10)
		case *float64:
			s = strconv.FormatFloat(*x, 'f', -1, 64)
		default:
			s = fmt.Sprint(f.At(i))
		}
		out[i] = &s
	}
	nf := data.NewField(f.Name, f.Labels, out)
	nf.Config = f.Config
	return nf
}

func truncateString(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	if utf8.ValidString(s) {
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
	}
	var sb strings.Builder
	sb.Grow(cut + len(truncatedSuffix))
	sb.WriteString(s[:cut])
	sb.WriteString(truncatedSuffix)
	return sb.String(), true
}

func textValue(v any) string {
	s, _ := textValueCapped(v)
	return s
}

func textValueCapped(v any) (string, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case []byte:
		truncated := false
		if len(x) > maxCellBytes/2 {
			x = x[:maxCellBytes/2]
			truncated = true
		}
		return "hex:" + hex.EncodeToString(x), truncated
	case goora.Clob:
		s = x.String
	case goora.NClob:
		s = x.String
	case goora.Blob:
		return textValueCapped(x.Data)
	default:
		s = fmt.Sprint(v)
	}
	return truncateString(s, maxCellBytes)
}

func jsonTextValue(v any) string {
	s, _ := jsonTextValueCapped(v)
	return s
}

func jsonTextValueCapped(v any) (string, bool) {
	var b []byte
	switch x := v.(type) {
	case []byte:
		b = x
	case goora.Blob:
		b = x.Data
	default:
		return textValueCapped(v)
	}
	if len(b) <= maxCellBytes {
		if utf8.Valid(b) {
			return string(b), false
		}
		return textValueCapped(b)
	}
	// If a driver byte budget (e.g. maxCellBytes+1) cut mid-rune, back up to a rune start before validating UTF-8.
	cut := maxCellBytes
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	if utf8.Valid(b[:cut]) {
		var sb strings.Builder
		sb.Grow(cut + len(truncatedSuffix))
		sb.Write(b[:cut])
		sb.WriteString(truncatedSuffix)
		return sb.String(), true
	}
	return textValueCapped(b)
}
func fieldFor(name, typ string, precision, scale int64, decimal bool) *data.Field {
	typ = strings.ToUpper(typ)
	switch {
	case strings.Contains(typ, "TIMESTAMP") || typ == "DATE" || strings.HasPrefix(typ, "TIMESTAMP"):
		return data.NewField(name, nil, []*time.Time{})
	case typ == "BOOLEAN" || typ == "TNSTYPE(252)":
		return data.NewField(name, nil, []*bool{})
	case typ == "NUMBER" || typ == "FLOAT" || typ == "IBFLOAT" || typ == "IBDOUBLE" || typ == "BFLOAT" || typ == "BDOUBLE" || strings.Contains(typ, "BINARY_FLOAT") || strings.Contains(typ, "BINARY_DOUBLE"):
		if typ == "NUMBER" && decimal && scale == 0 && precision > 0 && precision <= 18 {
			return data.NewField(name, nil, []*int64{})
		}
		return data.NewField(name, nil, []*float64{})
	default:
		return data.NewField(name, nil, []*string{})
	}
}
func appendValue(f *data.Field, v any) error {
	_, err := appendColumnValue(f, v, false)
	return err
}

func appendColumnValue(f *data.Field, v any, isJSON bool) (bool, error) {
	_, truncated, err := appendColumnValueWithOptions(f, v, isJSON, false, nil)
	return truncated, err
}

func appendColumnValueWithOptions(f *data.Field, v any, isJSON bool, stringMode bool, naiveLoc *time.Location) (*data.Field, bool, error) {
	switch n := v.(type) {
	case goora.Number:
		var err error
		v, err = (&n).String()
		if err != nil {
			return f, false, err
		}
	case *goora.Number:
		if n != nil {
			var err error
			v, err = n.String()
			if err != nil {
				return f, false, err
			}
		} else {
			v = nil
		}
	}
	if stringMode {
		if v == nil {
			s := "(null)"
			f.Append(&s)
			return f, false, nil
		}
		switch x := v.(type) {
		case time.Time:
			s := reinterpretNaiveTime(x, naiveLoc).Format(time.RFC3339Nano)
			f.Append(&s)
			return f, false, nil
		case goora.TimeStamp:
			s := reinterpretNaiveTime(time.Time(x), naiveLoc).Format(time.RFC3339Nano)
			f.Append(&s)
			return f, false, nil
		case goora.TimeStampTZ:
			s := time.Time(x).Format(time.RFC3339Nano)
			f.Append(&s)
			return f, false, nil
		}
		var s string
		var truncated bool
		if isJSON {
			s, truncated = jsonTextValueCapped(v)
		} else {
			s, truncated = textValueCapped(v)
		}
		f.Append(&s)
		return f, truncated, nil
	}
	if v == nil {
		f.Append(nil)
		return f, false, nil
	}
	switch f.Type() {
	case data.FieldTypeNullableTime:
		var t time.Time
		switch x := v.(type) {
		case time.Time:
			t = reinterpretNaiveTime(x, naiveLoc)
		case goora.TimeStamp:
			t = reinterpretNaiveTime(time.Time(x), naiveLoc)
		case goora.TimeStampTZ:
			t = time.Time(x)
		default:
			return f, false, fmt.Errorf("column %s: unexpected timestamp type", f.Name)
		}
		f.Append(&t)
	case data.FieldTypeNullableInt64:
		raw := fmt.Sprint(v)
		if !isFloat64Exact(raw) {
			f = promoteNumericFieldToString(f)
			s, truncated := truncateString(raw, maxCellBytes)
			f.Append(&s)
			return f, truncated, nil
		}
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil {
			return f, false, fmt.Errorf("column %s: integer overflow or invalid number", f.Name)
		}
		f.Append(&n)
	case data.FieldTypeNullableFloat64:
		raw := fmt.Sprint(v)
		if !isFloat64Exact(raw) {
			f = promoteNumericFieldToString(f)
			s, truncated := truncateString(raw, maxCellBytes)
			f.Append(&s)
			return f, truncated, nil
		}
		n, e := strconv.ParseFloat(raw, 64)
		if e != nil {
			return f, false, fmt.Errorf("column %s: invalid numeric value", f.Name)
		}
		f.Append(&n)
	case data.FieldTypeNullableBool:
		var b bool
		switch x := v.(type) {
		case bool:
			b = x
		default:
			n, e := strconv.ParseBool(fmt.Sprint(v))
			if e != nil {
				return f, false, fmt.Errorf("column %s: invalid boolean", f.Name)
			}
			b = n
		}
		f.Append(&b)
	default:
		var s string
		var truncated bool
		if isJSON {
			s, truncated = jsonTextValueCapped(v)
		} else {
			s, truncated = textValueCapped(v)
		}
		f.Append(&s)
		return f, truncated, nil
	}
	return f, false, nil
}
func readFrameWithOptions(rows *sql.Rows, ref string, maxRows int, opts frameOptions) (*data.Frame, error) {
	cols, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	frameName := ref
	if opts.FrameNameMode == "response" {
		frameName = "response"
	}
	stringMode := opts.OutputMode == "string"
	frame := data.NewFrame(frameName)
	frame.RefID = ref
	isJSON := make([]bool, len(cols))
	colNaiveLoc := make([]*time.Location, len(cols))
	for i, c := range cols {
		p, s, ok := c.DecimalSize()
		dbType := c.DatabaseTypeName()
		isJSON[i] = strings.EqualFold(dbType, "JSON")
		if opts.NaiveLoc != nil && isNaiveTimeType(dbType) {
			colNaiveLoc[i] = opts.NaiveLoc
		}
		if stringMode {
			frame.Fields = append(frame.Fields, data.NewField(c.Name(), nil, []*string{}))
		} else {
			frame.Fields = append(frame.Fields, fieldFor(c.Name(), dbType, p, s, ok))
		}
	}
	vals := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if len(cols) > 0 && maxRows > 10000000/len(cols) {
		maxRows = 10000000 / len(cols)
	}
	count := 0
	cellTruncated := false
	textBytes := 0
	for rows.Next() {
		if count >= maxRows {
			frame.Meta = &data.FrameMeta{Notices: []data.Notice{{Severity: data.NoticeSeverityWarning, Text: fmt.Sprintf("Result truncated at maxRows=%d", maxRows)}}}
			break
		}
		if textBytes >= maxFrameBytes {
			frame.Meta = &data.FrameMeta{Notices: []data.Notice{{Severity: data.NoticeSeverityWarning, Text: fmt.Sprintf("Result truncated after %d bytes of text data", maxFrameBytes)}}}
			break
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			nf, truncated, err := appendColumnValueWithOptions(frame.Fields[i], v, isJSON[i], stringMode, colNaiveLoc[i])
			if err != nil {
				return nil, err
			}
			frame.Fields[i] = nf
			if truncated {
				cellTruncated = true
			}
			if f := frame.Fields[i]; f.Len() > 0 {
				if s, ok := f.At(f.Len() - 1).(*string); ok && s != nil {
					textBytes += len(*s)
				}
			}
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cellTruncated {
		if frame.Meta == nil {
			frame.Meta = &data.FrameMeta{}
		}
		frame.Meta.Notices = append(frame.Meta.Notices, data.Notice{
			Severity: data.NoticeSeverityWarning,
			Text:     fmt.Sprintf("One or more cell values truncated at %d bytes", maxCellBytes),
		})
	}
	return frame, nil
}

// fillTimeGrid fills absent buckets after long-to-wide conversion. A cell budget
// prevents sparse user SQL from expanding into unbounded memory allocations.
func fillTimeGrid(frame *data.Frame, step time.Duration, fill *data.FillMissing, maxRows int) (*data.Frame, error) {
	if fill == nil || step <= 0 || frame.Rows() < 2 {
		return frame, nil
	}
	ti := -1
	for i, f := range frame.Fields {
		// LongToWide emits a non-nullable time field; wide input keeps it nullable.
		if f.Type().Time() {
			ti = i
			break
		}
	}
	if ti < 0 {
		return frame, nil
	}
	timeAt := func(row int) *time.Time {
		v, ok := frame.Fields[ti].ConcreteAt(row)
		if !ok {
			return nil
		}
		t, ok := v.(time.Time)
		if !ok {
			return nil
		}
		return &t
	}
	first := timeAt(0)
	if first == nil {
		return nil, fmt.Errorf("time series cannot have null timestamps")
	}
	last := timeAt(frame.Rows() - 1)
	if last == nil {
		return nil, fmt.Errorf("time series cannot have null timestamps")
	}
	if last.Sub(*first)%step != 0 {
		return nil, fmt.Errorf("time series must use aligned buckets")
	}
	count := last.Sub(*first)/step + 1
	if count < 1 || count > time.Duration(maxRows) || int64(count)*int64(len(frame.Fields)) > 10000000 {
		return nil, fmt.Errorf("fill would exceed maxRows or time-series cell limit")
	}
	out := data.NewFrame(frame.Name)
	out.RefID = frame.RefID
	out.Meta = frame.Meta
	for _, f := range frame.Fields {
		n := data.NewField(f.Name, f.Labels, []*float64{})
		switch f.Type() {
		case data.FieldTypeNullableTime, data.FieldTypeTime:
			n = data.NewField(f.Name, f.Labels, []*time.Time{})
		case data.FieldTypeNullableInt64:
			n = data.NewField(f.Name, f.Labels, []*int64{})
		case data.FieldTypeNullableFloat64:
		default:
			return nil, fmt.Errorf("time series fill requires numeric fields")
		}
		n.Config = f.Config
		out.Fields = append(out.Fields, n)
	}
	row := 0
	prev := make([]any, len(frame.Fields))
	for bucket := *first; !bucket.After(*last); bucket = bucket.Add(step) {
		var actual *time.Time
		if row < frame.Rows() {
			actual = timeAt(row)
			if actual == nil || actual.Before(bucket) {
				return nil, fmt.Errorf("time series must be sorted and use aligned buckets")
			}
		}
		exists := actual != nil && actual.Equal(bucket)
		for i, f := range out.Fields {
			if i == ti {
				t := bucket
				f.Append(&t)
				continue
			}
			var value any
			if exists {
				if !frame.Fields[i].NilAt(row) {
					value = frame.Fields[i].At(row)
				}
			} else {
				switch fill.Mode {
				case data.FillModePrevious:
					value = prev[i]
				case data.FillModeValue:
					if f.Type() == data.FieldTypeNullableInt64 {
						v := int64(fill.Value)
						value = &v
					} else {
						v := fill.Value
						value = &v
					}
				}
			}
			f.Append(value)
			if value != nil {
				prev[i] = value
			}
		}
		if exists {
			row++
		}
	}
	return out, nil
}

func promoteForFill(frame *data.Frame, fill *data.FillMissing) {
	if fill == nil || fill.Mode != data.FillModeValue {
		return
	}
	for i, f := range frame.Fields {
		if f.Type() != data.FieldTypeNullableInt64 {
			continue
		}
		values := make([]*float64, f.Len())
		for j := range values {
			if !f.NilAt(j) {
				n := float64(*f.At(j).(*int64))
				values[j] = &n
			}
		}
		n := data.NewField(f.Name, f.Labels, values)
		n.Config = f.Config
		frame.Fields[i] = n
	}
}
