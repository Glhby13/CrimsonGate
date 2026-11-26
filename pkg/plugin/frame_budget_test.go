package plugin

import (
	"context"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/grafana/grafana-plugin-sdk-go/backend"

	"github.com/Glhby13/CrimsonGate/pkg/models"
)

func TestReadFrameStopsAtTextByteBudget(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cell := strings.Repeat("a", maxCellBytes)
	total := maxFrameBytes/maxCellBytes + 5
	rows := sqlmock.NewRows([]string{"v"})
	for i := 0; i < total; i++ {
		rows.AddRow(cell)
	}
	m.ExpectQuery("SELECT").WillReturnRows(rows)
	d := Datasource{db: db, settings: &models.PluginSettings{QueryTimeoutSeconds: 20, MaxRows: 10000}}
	r := d.query(context.Background(), backend.DataQuery{RefID: "A", JSON: []byte(`{"rawSql":"SELECT v FROM t","format":"table"}`)})
	if r.Error != nil {
		t.Fatal(r.Error)
	}
	f := r.Frames[0]
	if got, want := f.Rows(), maxFrameBytes/maxCellBytes; got != want {
		t.Fatalf("rows = %d, want %d", got, want)
	}
	if f.Meta == nil || len(f.Meta.Notices) != 1 || !strings.Contains(f.Meta.Notices[0].Text, "bytes of text data") {
		t.Fatal("expected frame byte budget notice")
	}
}
