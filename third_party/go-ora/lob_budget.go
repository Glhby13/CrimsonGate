package go_ora

import (
	"fmt"

	"github.com/sijms/go-ora/v2/configurations"
)

// With LOB FETCH=STREAM and a per-value budget (MAX JSON BYTES), every row of a
// fetch batch is materialized by decodePrim before the caller sees the first one,
// so row limits applied by the caller cannot bound memory. These limits do.
const (
	// lobFetchBatchBytes sizes follow-up fetches: worst-case LOB content per batch.
	lobFetchBatchBytes = 16 << 20
	// maxLobBatchBytes is the hard cap on LOB content retained for one batch. It
	// also covers the first (prefetch) batch, whose size is chosen before the
	// column types are known.
	maxLobBatchBytes = 128 << 20
)

func lobBudgetActive(opt *configurations.ConnectionConfig) bool {
	return opt != nil && opt.Lob == configurations.STREAM && opt.MaxJsonBytes > 0
}

// fetchRowCount returns how many rows to request per fetch, or 0 to keep the
// current value.
func fetchRowCount(columns []ParameterInfo, opt *configurations.ConnectionConfig) int {
	budgeted := lobBudgetActive(opt)
	rowSize, lobColumns := 0, 0
	for i := range columns {
		col := &columns[i]
		if col.isLobType() {
			lobColumns++
			rowSize += 86
		} else if col.isLongType() {
			rowSize += 2
		} else {
			rowSize += col.MaxLen
		}
	}
	if rowSize <= 0 {
		return 0
	}
	rows := (0x20000 / rowSize) + 1
	if budgeted && lobColumns > 0 {
		limit := int64(1)
		if perValue := opt.MaxJsonBytes; perValue <= lobFetchBatchBytes/int64(lobColumns) {
			limit = lobFetchBatchBytes / (perValue * int64(lobColumns))
		}
		if limit < int64(rows) {
			rows = int(limit)
		}
	}
	return rows
}

// lobBatch accumulates the LOB content retained while decoding one batch.
type lobBatch struct {
	enabled bool
	bytes   int64
}

func (b *lobBatch) add(n int) error {
	if !b.enabled {
		return nil
	}
	b.bytes += int64(n)
	if b.bytes > maxLobBatchBytes {
		return fmt.Errorf("LOB content in one fetch batch exceeds %d bytes; select fewer LOB columns or shorten them with DBMS_LOB.SUBSTR", int64(maxLobBatchBytes))
	}
	return nil
}
