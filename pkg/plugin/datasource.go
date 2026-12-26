package plugin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/instancemgmt"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	_ backend.QueryDataHandler      = (*Datasource)(nil)
	_ backend.CheckHealthHandler    = (*Datasource)(nil)
	_ backend.CallResourceHandler   = (*Datasource)(nil)
	_ instancemgmt.InstanceDisposer = (*Datasource)(nil)
)

type Datasource struct {
	db       *sql.DB
	settings *models.PluginSettings
	naiveLoc *time.Location
	// initErr is set when the saved settings are invalid. The instance is still returned so queries,
	// health checks and resource calls can show the reason; a factory error is reduced by Grafana to
	// "An error occurred within the plugin".
	initErr string
}

func NewDatasource(_ context.Context, source backend.DataSourceInstanceSettings) (instancemgmt.Instance, error) {
	// Settings validation messages are static strings that never echo user input, so they are safe to show.
	s, err := models.LoadPluginSettings(source)
	if err != nil {
		return &Datasource{initErr: err.Error()}, nil
	}
	naiveLoc, err := models.ParseTimeZone(s.NaiveTimeZone)
	if err != nil {
		return &Datasource{initErr: err.Error()}, nil
	}
	c, err := connector(s)
	if err != nil {
		return &Datasource{initErr: safeError(err)}, nil
	}
	db := sql.OpenDB(c)
	configurePool(db, s)
	return &Datasource{db: db, settings: s, naiveLoc: naiveLoc}, nil
}

func configurePool(db *sql.DB, s *models.PluginSettings) {
	db.SetMaxOpenConns(s.MaxOpenConns)
	db.SetMaxIdleConns(s.MaxIdleConns)
	lifetime := defaultConnMaxLifetime
	if s.ConnMaxLifetimeSeconds > 0 {
		lifetime = time.Duration(s.ConnMaxLifetimeSeconds) * time.Second
	}
	db.SetConnMaxLifetime(lifetime)
	idleTime := defaultConnMaxIdleTime
	if lifetime < idleTime {
		idleTime = lifetime
	}
	db.SetConnMaxIdleTime(idleTime)
}
func (d *Datasource) Dispose() {
	if d.db != nil {
		_ = d.db.Close()
	}
}

// maxEpochSeconds is the largest |seconds| whose nanosecond value fits in an int64 (about year 2262).
const maxEpochSeconds = float64(math.MaxInt64) / 1e9

type queryFormat string

const (
	queryFormatTable      queryFormat = "table"
	queryFormatTimeSeries queryFormat = "time_series"
)

// UnmarshalJSON accepts backend string formats ("table", "time_series", "") as well as
// @grafana/plugin-ui numeric QueryFormat values (0 = Timeseries, 1 = Table).
func (f *queryFormat) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		*f = ""
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = queryFormat(s)
		return nil
	}
	var num float64
	if err := json.Unmarshal(b, &num); err != nil {
		return err
	}
	if n, err := strconv.ParseInt(string(b), 10, 64); err == nil {
		switch n {
		case 0:
			*f = queryFormatTimeSeries
		case 1:
			*f = queryFormatTable
		default:
			*f = queryFormat(b)
		}
		return nil
	}
	*f = queryFormat(b)
	return nil
}

type queryModel struct {
	RawSQL       string      `json:"rawSql"`
	LegacySQL    string      `json:"o_sql"`
	LegacyParsed string      `json:"o_parsed"`
	Format       queryFormat `json:"format"`
	Hide         bool        `json:"hide"`
}

func (m queryModel) effectiveSQL() string {
	if strings.TrimSpace(m.RawSQL) != "" {
		return m.RawSQL
	}
	if strings.TrimSpace(m.LegacySQL) != "" {
		return m.LegacySQL
	}
	return m.LegacyParsed
}

func (d *Datasource) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	r := backend.NewQueryDataResponse()
	if d.initErr != "" {
		for _, q := range req.Queries {
			r.Responses[q.RefID] = backend.ErrDataResponse(backend.StatusBadRequest, d.initErr)
		}
		return r, nil
	}
	// Queries of one request are independent (alert rules and mixed panels send several), so run them
	// concurrently, bounded by the connection pool, instead of paying for each round trip in sequence.
	pool := 1
	if d.settings != nil {
		pool = d.settings.MaxOpenConns
	}
	limit := min(max(pool, 1), maxParallelQueries, len(req.Queries))
	if limit <= 1 {
		for _, q := range req.Queries {
			r.Responses[q.RefID] = d.query(ctx, q)
		}
		return r, nil
	}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, limit)
	)
	for _, q := range req.Queries {
		sem <- struct{}{}
		wg.Add(1)
		go func(q backend.DataQuery) {
			defer wg.Done()
			defer func() { <-sem }()
			resp := d.query(ctx, q)
			mu.Lock()
			r.Responses[q.RefID] = resp
			mu.Unlock()
		}(q)
	}
	wg.Wait()
	return r, nil
}

// maxParallelQueries caps how many queries of a single request run at the same time.
const maxParallelQueries = 8

func (d *Datasource) query(ctx context.Context, q backend.DataQuery) backend.DataResponse {
	var m queryModel
	if len(q.JSON) == 0 {
		return backend.DataResponse{}
	}
	if err := json.Unmarshal(q.JSON, &m); err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, "invalid query JSON")
	}
	rawSQL := m.effectiveSQL()
	if m.Hide || strings.TrimSpace(rawSQL) == "" {
		return backend.DataResponse{}
	}
	if m.Format != "" && m.Format != queryFormatTable && m.Format != queryFormatTimeSeries {
		return backend.ErrDataResponse(backend.StatusBadRequest, "format must be table or time_series")
	}
	var fillStep time.Duration
	query, fill, err := expandMacrosWithOptions(rawSQL, q, macroOptions{CompatTimeRangeMacro: d.settings.CompatTimeRangeMacro}, &fillStep)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	if d.settings.IsReadOnly() {
		if err := validateReadOnlySQL(query); err != nil {
			return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(d.settings.QueryTimeoutSeconds)*time.Second)
	defer cancel()
	rows, err := d.db.QueryContext(ctx, query)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, queryError(ctx, err))
	}
	defer func() { _ = rows.Close() }()
	frame, err := readFrameWithOptions(rows, q.RefID, d.settings.MaxRows, frameOptions{
		OutputMode:    d.settings.OutputMode,
		FrameNameMode: d.settings.FrameNameMode,
		NaiveLoc:      d.naiveLoc,
	})
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, queryError(ctx, err))
	}
	if m.Format == queryFormatTimeSeries && len(frame.Fields) > 0 {
		// Epoch grouping and user-supplied epoch time columns are seconds since UTC epoch.
		for i, f := range frame.Fields {
			if strings.EqualFold(f.Name, "time") && f.Type() != data.FieldTypeNullableTime {
				times := make([]*time.Time, f.Len())
				for j := 0; j < f.Len(); j++ {
					v := f.At(j)
					var n float64
					switch x := v.(type) {
					case *float64:
						if x == nil {
							continue
						}
						n = *x
					case *int64:
						if x == nil {
							continue
						}
						n = float64(*x)
					default:
						return backend.ErrDataResponse(backend.StatusBadRequest, "time column must be a timestamp or epoch seconds")
					}
					if math.IsNaN(n) || math.Abs(n) > maxEpochSeconds {
						return backend.ErrDataResponse(backend.StatusBadRequest, "time column epoch value is out of range: values must be seconds since 1970 (not milliseconds)")
					}
					t := time.Unix(0, int64(n*1e9)).UTC()
					times[j] = &t
				}
				frame.Fields[i] = data.NewField("time", nil, times)
			}
		}
		promoteForFill(frame, fill)
		schema := frame.TimeSeriesSchema()
		if schema.Type == data.TimeSeriesTypeLong && frame.Rows() > 0 {
			meta := frame.Meta
			frame, err = data.LongToWideWithLimit(frame, fill, min(int64(10000000), int64(d.settings.MaxRows)*int64(len(frame.Fields))))
			if err != nil {
				return backend.ErrDataResponse(backend.StatusBadRequest, "time series conversion failed: sort time ascending and provide numeric values")
			}
			frame.Meta = meta
		} else if schema.Type != data.TimeSeriesTypeWide && frame.Rows() > 0 {
			return backend.ErrDataResponse(backend.StatusBadRequest, "time_series requires a time column and numeric values")
		}
		frame, err = fillTimeGrid(frame, fillStep, fill, d.settings.MaxRows)
		if err != nil {
			return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
		}
		if frame.Meta == nil {
			frame.Meta = &data.FrameMeta{}
		}
		frame.Meta.Type = data.FrameTypeTimeSeriesWide
	}
	return backend.DataResponse{Frames: data.Frames{frame}}
}

var versionPattern = regexp.MustCompile(`\d+\.\d+(?:\.\d+)*`)

func shouldFallbackVersionQuery(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}
	s := err.Error()
	for _, code := range []string{"ORA-00942", "ORA-01031", "ORA-00904", "ORA-04043"} {
		if strings.Contains(s, code) {
			return true
		}
	}
	return false
}

func (d *Datasource) version(ctx context.Context) (string, error) {
	var banner string
	err := d.db.QueryRowContext(ctx, "SELECT banner FROM v$version WHERE ROWNUM=1").Scan(&banner)
	if err != nil {
		if !shouldFallbackVersionQuery(err) {
			return "", err
		}
		rows, e := d.db.QueryContext(ctx, "SELECT * FROM PRODUCT_COMPONENT_VERSION")
		if e != nil {
			return "", e
		}
		defer func() { _ = rows.Close() }()
		cols, e := rows.Columns()
		if e != nil {
			return "", e
		}
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		for rows.Next() {
			if e = rows.Scan(dest...); e != nil {
				return "", e
			}
			var product, version string
			for i, name := range cols {
				if strings.EqualFold(name, "PRODUCT") {
					product = fmt.Sprint(values[i])
				}
				if strings.EqualFold(name, "VERSION") {
					version = fmt.Sprint(values[i])
				}
			}
			if strings.Contains(strings.ToUpper(product), "ORACLE") {
				return versionPattern.FindString(version), nil
			}
		}
		if e = rows.Err(); e != nil {
			return "", e
		}
		return "", fmt.Errorf("oracle version not available")
	}
	v := versionPattern.FindString(banner)
	if v == "" {
		return "", fmt.Errorf("oracle version not available")
	}
	return v, nil
}
func (d *Datasource) CheckHealth(ctx context.Context, _ *backend.CheckHealthRequest) (*backend.CheckHealthResult, error) {
	if d.initErr != "" {
		return &backend.CheckHealthResult{Status: backend.HealthStatusError, Message: d.initErr}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(d.settings.QueryTimeoutSeconds)*time.Second)
	defer cancel()
	v, err := d.version(ctx)
	if err != nil {
		return &backend.CheckHealthResult{Status: backend.HealthStatusError, Message: safeError(err)}, nil
	}
	return &backend.CheckHealthResult{Status: backend.HealthStatusOk, Message: "Connected. Oracle " + v}, nil
}
func (d *Datasource) CallResource(ctx context.Context, req *backend.CallResourceRequest, sender backend.CallResourceResponseSender) error {
	send := func(status int, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return sender.Send(&backend.CallResourceResponse{Status: status, Headers: map[string][]string{"Content-Type": {"application/json"}}, Body: b})
	}
	if d.initErr != "" {
		return send(http.StatusBadRequest, map[string]string{"error": d.initErr})
	}
	if req.Method != http.MethodGet {
		return send(http.StatusMethodNotAllowed, map[string]string{"error": "GET required"})
	}
	u, err := url.Parse(req.URL)
	if err != nil {
		return send(http.StatusBadRequest, map[string]string{"error": "invalid resource URL"})
	}
	path := strings.Trim(req.Path, "/")
	if path == "" {
		path = strings.Trim(u.Path, "/")
	}
	params := u.Query()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(d.settings.QueryTimeoutSeconds)*time.Second)
	defer cancel()
	if path == "version" {
		v, e := d.version(ctx)
		if e != nil {
			return send(http.StatusBadGateway, map[string]string{"error": safeError(e)})
		}
		return send(http.StatusOK, map[string]string{"version": v})
	}
	var query string
	var args []any
	switch path {
	case "schemas":
		query = `SELECT DISTINCT owner FROM (SELECT owner FROM all_tables UNION SELECT owner FROM all_views) WHERE owner NOT IN ('SYS','SYSTEM','OUTLN','DBSNMP','APPQOSSYS','AUDSYS','CTXSYS','DVSYS','DVF','GSMADMIN_INTERNAL','LBACSYS','MDSYS','OJVMSYS','OLAPSYS','ORDDATA','ORDPLUGINS','ORDSYS','SI_INFORMTN_SCHEMA','WMSYS','XDB','XS$NULL','ANONYMOUS','APEX_PUBLIC_USER','FLOWS_FILES','DIP','ORACLE_OCM','REMOTE_SCHEDULER_AGENT','SYSBACKUP','SYSDG','SYSKM','SYSRAC','GGSYS','GSMCATUSER','GSMUSER','MDDATA','DGPDB_INT','SYS$UMF') AND owner NOT LIKE 'APEX\_%' ESCAPE '\' AND owner NOT LIKE 'FLOWS\_%' ESCAPE '\' ORDER BY owner`
	case "tables":
		if params.Get("schema") == "" {
			return send(400, map[string]string{"error": "schema is required"})
		}
		query = "SELECT table_name FROM all_tables WHERE owner=:1 UNION SELECT view_name FROM all_views WHERE owner=:2 ORDER BY 1"
		args = []any{params.Get("schema"), params.Get("schema")}
	case "columns":
		if params.Get("schema") == "" || params.Get("table") == "" {
			return send(400, map[string]string{"error": "schema and table are required"})
		}
		query = "SELECT column_name, data_type FROM all_tab_columns WHERE owner=:1 AND table_name=:2 ORDER BY column_id"
		args = []any{params.Get("schema"), params.Get("table")}
	default:
		return send(http.StatusNotFound, map[string]string{"error": "unknown resource"})
	}
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return send(502, map[string]string{"error": safeError(err)})
	}
	defer func() { _ = rows.Close() }()
	names := []string{}
	columns := []map[string]string{}
	for rows.Next() {
		if len(names)+len(columns) >= d.settings.MaxRows {
			return send(413, map[string]string{"error": "metadata exceeds maxRows"})
		}
		var name, typ string
		if path == "columns" {
			err = rows.Scan(&name, &typ)
			columns = append(columns, map[string]string{"name": name, "type": typ})
		} else {
			err = rows.Scan(&name)
			names = append(names, name)
		}
		if err != nil {
			return send(502, map[string]string{"error": safeError(err)})
		}
	}
	if err = rows.Err(); err != nil {
		return send(502, map[string]string{"error": safeError(err)})
	}
	if path == "columns" {
		return send(200, columns)
	}
	return send(200, names)
}
