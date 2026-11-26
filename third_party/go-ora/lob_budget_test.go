package go_ora

import (
	"strings"
	"testing"

	"github.com/sijms/go-ora/v2/configurations"
)

func TestFetchRowCountLobBudget(t *testing.T) {
	clob := ParameterInfo{}
	clob.DataType = OCIClobLocator
	num := ParameterInfo{MaxLen: 22}
	stream := &configurations.ConnectionConfig{}
	stream.Lob = configurations.STREAM
	stream.MaxJsonBytes = 1<<20 + 1
	inline := &configurations.ConnectionConfig{}
	inline.MaxJsonBytes = 1<<20 + 1

	cases := []struct {
		name string
		cols []ParameterInfo
		opt  *configurations.ConnectionConfig
		want int
	}{
		{"stream one lob is sized by content", []ParameterInfo{clob}, stream, 15},
		{"stream many lobs fetch one row", []ParameterInfo{clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob, clob}, stream, 1},
		{"stream without lob keeps locator formula", []ParameterInfo{num}, stream, 0x20000/22 + 1},
		{"inline keeps upstream formula", []ParameterInfo{clob}, inline, 0x20000/86 + 1},
		{"no columns", nil, stream, 0},
	}
	for _, c := range cases {
		if got := fetchRowCount(c.cols, c.opt); got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
}

func TestLobBatchHardCap(t *testing.T) {
	b := lobBatch{enabled: true}
	if err := b.add(maxLobBatchBytes); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	if err := b.add(1); err == nil || !strings.Contains(err.Error(), "LOB content in one fetch batch") {
		t.Fatalf("over the limit: %v", err)
	}
	off := lobBatch{}
	if err := off.add(maxLobBatchBytes + 1); err != nil {
		t.Fatalf("disabled batch must not limit: %v", err)
	}
}
