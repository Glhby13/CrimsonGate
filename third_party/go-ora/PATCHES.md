# Local Patches to `github.com/sijms/go-ora/v2` (v2.9.0)

Author / Agent: Antigravity (Gemini 4 Neon)

CrimsonGate vendors `github.com/sijms/go-ora/v2@v2.9.0` (MIT License, preserved in `LICENSE`) via a `go.mod` `replace` directive until upstream `v2` merges and releases the fixes below.

We stay on `v2.9.0` rather than upgrading to `v3.0.1` because `v3.0.1` currently has open regressions that affect CrimsonGate (`#784` empty `ColumnTypeDatabaseTypeName`, `#795` Oracle 19c connection error, `#785` broken `INTERVAL` scanning, `#776` untyped NULL queries, `#781` UDT `ErrBadConn`).

## Patch 1 — Advertise `O9LOGON_LONG_PASSWORD` (`data_type_nego.go`)

- **File:** `data_type_nego.go` (`buildTypeNego`, `CompileTimeCaps[4]`)
- **Change:** Changed `CompileTimeCaps[4]` (`TNS_CCAP_LOGON_TYPES`) from `106` (`0x6A`) to `234` (`0xEA` = `0x6A | 0x80`).
- **Why:** Byte 4 omitted bit `0x80` (`TNS_CCAP_O9LOGON_LONG_PASSWORD`). Without it, Oracle 12.2+/19c/23ai/26ai enforces the legacy 30-byte password limit and rejects valid >30-character passwords with `ORA-01017`, even though `auth_object.go` (`encryptPassword`) already encrypts arbitrary-length passwords correctly. `v3/data_type_nego.go` and `python-oracledb` already send `0xEA` (`234`).
- **Upstream status:**
  - Issue: https://github.com/sijms/go-ora/issues/774 (open)
  - PR: https://github.com/sijms/go-ora/pull/775 (open, not yet merged into `v2` master; latest `v2` tag is `v2.9.0`)

## Patch 2 — Report `"JSON"` database type name and bounded JSON LOB fetch (`result_set.go`, `parameter.go`, `lob.go`, `network/session.go`, `configurations/connect_config.go`)

- **Files:**
  - `result_set.go` (`ResultSet.ColumnTypeDatabaseTypeName`)
  - `parameter.go` (`ParameterInfo.decodeColumnValue`, `ParameterInfo.decodePrimValue`)
  - `lob.go` (`Lob.maxReadBytes`, `Lob.getData`, `Lob.readData`)
  - `network/session.go` (`Session.GetClrLimited`)
  - `configurations/connect_config.go` (`ConnectionConfig.MaxJsonBytes`, `ParseConfig` `"MAX JSON BYTES"`)
- **Change:**
  1. `ColumnTypeDatabaseTypeName` returns `"JSON"` when `col.IsJson` (`uds_flags & 0x500 > 0`) is true, instead of `"OCIBlobLocator"`.
  2. Added `Session.ReadClrInto(dst, maxBytes)` / `Session.GetClrLimited(maxBytes)` in `network/session.go` to enforce the byte budget **inside** CLR chunk reading: retains at most `maxBytes` directly in `dst` while draining any remaining wire bytes in 32 KiB steps without accumulating them, and compacts consumed `Session.inBuffer` prefixes on incoming `DATA` packets so multi-packet LOB reads do not retain unbounded buffer growth.
  3. Added optional `MaxJsonBytes` (`MAX JSON BYTES` query parameter, default `0` = unlimited):
     - In `INLINE` mode (`decodeColumnValue`), JSON `OCIBlobLocator` prefetches (server-bounded to `MaxCharLen=0x8000` / 32 KiB) are read via `session.GetClrLimited(jsonLimit)`. If the prefetched bytes already reach `jsonLimit`, no follow-up LOB read is issued (temporary LOB locators are still tracked for cleanup). Otherwise, when `size > len(par.BValue) && len(locator) > 0`, `decodePrim` reads via `Lob{..., maxReadBytes: jsonLimit}` (and `STREAM` mode `decodePrimValue` applies `maxReadBytes` to JSON LOBs as well).
     - `Lob.getData()` passes `lob.maxReadBytes` to `getDataWithOffsetSize` so Oracle `TNS_LOB_OP_READ` only transmits up to `maxReadBytes`, and `Lob.readData()` calls `session.GetClrLimited(remaining)` so even excess server chunks are drained without allocating beyond the budget. Non-JSON LOBs keep `maxReadBytes == 0` and call `session.GetClr()` unchanged.
- **Why:** Because `go-ora/v2` does not advertise OSON binary capability in `CompileTimeCaps`, Oracle 21c+/23ai+/26ai serializes native `JSON` columns/expressions to UTF-8 JSON text inside `OCIBlobLocator` with `col.IsJson = true`. Previously, callers could not distinguish JSON BLOBs from binary BLOBs via `ColumnTypeDatabaseTypeName()`, values > 32 KiB were silently truncated, and an unbounded LOB read could allocate arbitrarily large JSON documents in memory before CrimsonGate's 1 MiB cell cap.
- **Upstream status:** Drafted in `UPSTREAM_ISSUE.md` (not yet posted). Related upstream v3 work: https://github.com/sijms/go-ora/pull/797 (open).

## Patch 3 — Fix temporary-LOB batch cleanup offset (`command.go`)

- **File:** `command.go` (`defaultStmt.freeTemporaryLobs`, `forEachTempLobBatch`)
- **Change:** Replaced `start += end` with `start = end` (via `forEachTempLobBatch`).
- **Why:** With `start += end`, the second batch (`start=25000, end=50000`) advanced `start` to `75000`, silently skipping temporary LOB locators `50000..74999` (and larger gaps in subsequent batches) and leaking server-side temporary LOBs.

## Tests added

- `data_type_nego_test.go`: unit tests for `CompileTimeCaps[4]` (`O9LOGON_LONG_PASSWORD`), `ColumnTypeDatabaseTypeName` JSON vs non-JSON behavior, `MaxJsonBytes` config/LOB read-budget capping (JSON vs non-JSON), `GetClrLimited` 4 MiB multi-chunk bounded drain + allocation check, and `forEachTempLobBatch` across 3+ batches.
- `urowid_test.go`: added `//go:build ignore` because upstream v2.9.0 shipped a non-compiling test (`stmt.read(dataSet)` type mismatch, tracked in upstream issue https://github.com/sijms/go-ora/issues/782), which otherwise blocks running `go test` in `third_party/go-ora`.
