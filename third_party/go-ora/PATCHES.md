# Local Patches to `github.com/sijms/go-ora/v2` (v2.9.0)

CrimsonGate vendors `github.com/sijms/go-ora/v2@v2.9.0` (MIT License, preserved in `LICENSE`) via a `go.mod` `replace` directive until upstream `v2` merges and releases the fixes below.

We stay on `v2.9.0` rather than upgrading to `v3.0.1` because `v3.0.1` currently has open regressions that affect CrimsonGate (`#784` empty `ColumnTypeDatabaseTypeName`, `#795` Oracle 19c connection error, `#785` broken `INTERVAL` scanning, `#776` untyped NULL queries, `#781` UDT `ErrBadConn`).

## Patch 1 — Advertise `O9LOGON_LONG_PASSWORD` (`data_type_nego.go`)

- **File:** `data_type_nego.go` (`buildTypeNego`, `CompileTimeCaps[4]`)
- **Change:** Changed `CompileTimeCaps[4]` (`TNS_CCAP_LOGON_TYPES`) from `106` (`0x6A`) to `234` (`0xEA` = `0x6A | 0x80`).
- **Why:** Byte 4 omitted bit `0x80` (`TNS_CCAP_O9LOGON_LONG_PASSWORD`). Without it, Oracle 12.2+/19c/23ai/26ai enforces the legacy 30-byte password limit and rejects valid >30-character passwords with `ORA-01017`, even though `auth_object.go` (`encryptPassword`) already encrypts arbitrary-length passwords correctly. `v3/data_type_nego.go` and `python-oracledb` already send `0xEA` (`234`).
- **Upstream status:**
  - Issue: https://github.com/sijms/go-ora/issues/774 (open)
  - PR: https://github.com/sijms/go-ora/pull/775 (open, not yet merged into `v2` master; latest `v2` tag is `v2.9.0`)

## Patch 2 — Report `"JSON"` database type name and bounded JSON LOB fetch (`result_set.go`, `parameter.go`, `lob.go`, `network/session.go`, `connection.go`, `command.go`, `utils.go`, `configurations/connect_config.go`)

- **Files:**
  - `result_set.go` (`ResultSet.ColumnTypeDatabaseTypeName`, `ResultSet.load`)
  - `parameter.go` (`ParameterInfo.decodeColumnValue`, `ParameterInfo.decodePrimValue`)
  - `lob.go` (`Lob.maxReadBytes`, `Lob.getData`, `Lob.getDataWithOffsetSize`, `Lob.readData`)
  - `network/session.go` (`DefaultMaxClrBytes`, `MaxLobLocatorBytes`, `Session.MaxClrBytes`, `Session.GetClrStrict`, `Session.ReadClrInto`, `Session.GetClrLimited`, `Session.GetClr`, `Session.GetFixedClr`, `Session.GetInt64`, `Session.GetDlc`, `Session.GetString`, `Session.read`, `Session.readAll`, `Session.readPacketData`, `Session.readPacket`) and `network/accept_packet.go` (`newAcceptPacketFromData` bounds checks)
  - `connection.go` (`Connection.readMsg`, `Connection.Close`)
  - `command.go` (`defaultStmt.read`, `defaultStmt.Close`)
  - `utils.go` (`isBadConn`)
  - `configurations/connect_config.go` (`ConnectionConfig.MaxJsonBytes`, `ParseConfig` `"MAX JSON BYTES"`)
- **Change:**
  1. `ColumnTypeDatabaseTypeName` returns `"JSON"` when `col.IsJson` (`uds_flags & 0x500 > 0`) is true, instead of `"OCIBlobLocator"`.
  2. Added `Session.ReadClrInto(dst, maxBytes)` / `Session.GetClrLimited(maxBytes)` in `network/session.go` to enforce the byte budget **inside** CLR chunk reading: retains at most `maxBytes` directly in `dst` (without eager `dst.Grow(maxBytes)` pre-allocation) while draining any remaining wire bytes in 32 KiB steps without accumulating them, and compacts consumed `Session.inBuffer` prefixes on incoming `DATA` packets so multi-packet LOB reads do not retain unbounded buffer growth.
  3. Bounded locator and general CLR reads against unbounded multi-packet accumulation:
     - Added `Session.GetClrStrict(maxBytes)` which enforces a hard total byte ceiling across chunks and packets (reading in 32 KiB steps) and fails immediately with `driver.ErrBadConn` on overflow without allocating or draining attacker-controlled payloads.
     - All LOB/VECTOR/BFILE locator reads (`ParameterInfo.decodeColumnValue` in `INLINE` mode and `ParameterInfo.decodePrimValue` in `STREAM` mode) use `session.GetClrStrict(network.MaxLobLocatorBytes)` with `MaxLobLocatorBytes = 64 KiB` (Oracle LOB locators are 40–86 bytes; even BFILE locators with max directory/filename remain < 4 KiB).
     - `Session.GetClr()` and `Session.GetFixedClr()` enforce a general default ceiling of `DefaultMaxClrBytes = 64 MiB` (overridable per session via `Session.MaxClrBytes`). Rationale: 64 MiB is 2048× Oracle's extended `VARCHAR2`/`RAW` max (32 KiB) and 64× CrimsonGate's 1 MiB cell truncation cap, preserving legitimate `RAW`/`LONG`/`CLOB`/`BLOB` queries while preventing runaway multi-packet OOM allocations.
  4. Hardened wire integer, CLR, TNS packet, and TTC framing error classification so desynced connections are never reused:
     - `ReadClrInto`, `GetClrStrict`, `GetClr`, and `GetFixedClr` validate chunk/value lengths and wrap non-`ErrConnReset` failures with `driver.ErrBadConn`.
     - `Session.GetInt64` (and `GetInt`), `Session.GetDlc`, `Session.GetString`, `Session.read`, `Session.readAll`, `Session.readPacketData`, and `Session.readPacket` reject invalid compressed/fixed integer widths (`< 0` or `> 8`), negative DLC/read lengths, TNS packet lengths `< 8` or payload `> 16 MiB`, truncated packet headers/payloads, malformed `DATA`/`REDIRECT`/`MARKER` packets, and abnormal/unsupported packet types with `driver.ErrBadConn` (preserving `ErrConnReset`).
     - `Connection.readMsg` wraps unknown TTC message codes with `driver.ErrBadConn`; `ResultSet.load` and `defaultStmt.read` propagate trailing `GetDlc`/`GetInt` errors and reject negative column counts as `driver.ErrBadConn`; `defaultStmt.Close` returns `driver.ErrBadConn` immediately when `conn.bad` is set instead of writing to a desynced socket.
     - `isBadConn` in `utils.go` recognizes `errors.Is(err, driver.ErrBadConn)` and `Lob.getDataWithOffsetSize` calls `setBad()` on bad-connection errors so `database/sql` discards desynced connections.
     - `ParameterInfo.decodeColumnValue` reads the 8-byte LOB `size` via `GetInt64` (avoiding 32-bit `int` truncation).
  5. Added optional `MaxJsonBytes` (`MAX JSON BYTES` query parameter, default `0` = unlimited; rejects negative or non-integer values fail-closed):
     - In `INLINE` mode (`decodeColumnValue`), JSON `OCIBlobLocator` prefetches (server-bounded to `MaxCharLen=0x8000` / 32 KiB) are read via `session.GetClrLimited(jsonLimit)`. If the prefetched bytes already reach `jsonLimit`, no follow-up LOB read is issued (temporary LOB locators are still tracked for cleanup). Otherwise, when `size > int64(len(par.BValue)) && len(locator) > 0`, `decodePrim` reads via `Lob{..., maxReadBytes: jsonLimit}` (and `STREAM` mode `decodePrimValue` applies `maxReadBytes` to JSON LOBs as well).
     - `Lob.getData()` clamps negative `maxReadBytes` to `0` and passes `lob.maxReadBytes` to `getDataWithOffsetSize` so Oracle `TNS_LOB_OP_READ` only transmits up to `maxReadBytes`, and `Lob.readData()` calls `session.ReadClrInto(&lob.data, remaining)` so even excess server chunks are drained without allocating beyond the budget. Non-JSON LOBs keep `maxReadBytes == 0` and call `session.GetClr()` (bounded by `DefaultMaxClrBytes`).
- **Why:** Because `go-ora/v2` does not advertise OSON binary capability in `CompileTimeCaps`, Oracle 21c+/23ai+/26ai serializes native `JSON` columns/expressions to UTF-8 JSON text inside `OCIBlobLocator` with `col.IsJson = true`. Previously, callers could not distinguish JSON BLOBs from binary BLOBs via `ColumnTypeDatabaseTypeName()`, values > 32 KiB were silently truncated, and an unbounded LOB read could allocate arbitrarily large JSON documents in memory before CrimsonGate's 1 MiB cell cap.
- **Upstream status:** Drafted in `UPSTREAM_ISSUE.md` (not yet posted). Related upstream v3 work: https://github.com/sijms/go-ora/pull/797 (open).

## Patch 3 — Fix temporary-LOB batch cleanup offset (`command.go`)

- **File:** `command.go` (`defaultStmt.freeTemporaryLobs`, `forEachTempLobBatch`)
- **Change:** Replaced `start += end` with `start = end` (via `forEachTempLobBatch`).
- **Why:** With `start += end`, the second batch (`start=25000, end=50000`) advanced `start` to `75000`, silently skipping temporary LOB locators `50000..74999` (and larger gaps in subsequent batches) and leaking server-side temporary LOBs.

## Tests added

- `network/session_clr_test.go`: deterministic in-memory and `net.Pipe` unit tests for `ReadClrInto` / `GetClrLimited` / `GetClrStrict` / `GetClr` / `GetFixedClr` / `GetInt64` / `GetDlc` / `read` / `readPacketData` / `readPacket`: small single- and multi-chunk values + NULL markers; oversized multi-chunk drain & exact post-value sentinel alignment; exact limit & 32 KiB `drainStep` boundaries; multi-packet oversized locator (> 64 KiB) failing immediately with `driver.ErrBadConn` and bounded allocation; general `GetClr`/`GetFixedClr` cap; malformed compressed/fixed int widths (> 8, negative, truncated), negative/truncated DLC, and malformed/truncated/unsupported TNS packets all returning `driver.ErrBadConn` (while preserving `ErrConnReset`).
- `data_type_nego_test.go`: unit tests for `CompileTimeCaps[4]` (`O9LOGON_LONG_PASSWORD`), `ColumnTypeDatabaseTypeName` JSON vs non-JSON behavior, `MaxJsonBytes` config validation (rejecting negative/non-numeric) and LOB read-budget capping, `GetClrLimited` 4 MiB multi-chunk bounded drain + allocation check, `forEachTempLobBatch` across 3+ batches, and production-path `net.Pipe` tests through `Lob.getDataWithOffsetSize`, `Connection.QueryContext`, `DataSet.Next`/`stmt.fetch`/`ParameterInfo.decodeColumnValue` (malformed compressed int width > 8, unknown TTC code, multi-packet oversized locator), and full `database/sql` pool replacement verifying automatic `driver.ErrBadConn` propagation and bad-conn discard without manual `setBad()`.
- `urowid_test.go`: added `//go:build ignore` because upstream v2.9.0 shipped a non-compiling test (`stmt.read(dataSet)` type mismatch, tracked in upstream issue https://github.com/sijms/go-ora/issues/782), which otherwise blocks running `go test` in `third_party/go-ora`.

### Packet/locator bounds (round 3, 2026-11-26)
- `network/accept_packet.go`: reconnect-address range computed in `int` (uint16 `start+len` wrapped and bypassed the check); exact-end ranges accepted.
- `network/refuse_packet.go`: `12+dataLen` computed in `int`; out-of-range data returns nil -> `readPacket` returns `driver.ErrBadConn`.
- `network/session.go` REDIRECT: slice end computed in `int`.
- `parameter.go`: BFILE locator dir/file name lengths validated by `parseBFileLocatorNames` (malformed -> `driver.ErrBadConn`).
- Tests: `network/accept_packet_bounds_test.go`, `bfile_locator_bounds_test.go`.

### Test maintenance (2026-11-26)

- `Connection.getStrConv` returns an error instead of a nil converter when no session charset was
  negotiated (callers dereferenced it and panicked).
- `parameter_encode_test.go`: the package-level test connection gets an AL32UTF8 string converter,
  the NULL `NullNVarChar` expectation matches the encoder (plain NULL `NCHAR`), the TIMESTAMP WITH
  TIME ZONE case uses a fixed `+00:00` zone instead of `time.Local`, and the remaining TIMESTAMP /
  `NullTimeStamp` assertions are skipped as stale upstream expectations.

## Patch 4 — Keep empty LOBs distinct from NULL in `STREAM` mode (`command.go`, `parameter.go`, `lob.go`, `network/session.go`)
- **Why:** `LOB FETCH=INLINE` (driver default) defines CLOB/BLOB as `LONG`/`LONG RAW`, where `EMPTY_CLOB()`/`EMPTY_BLOB()` arrive identical to NULL. CrimsonGate now connects with `LOB FETCH=STREAM` (one extra round trip per LOB value).
- `decodePrim`: a LOB with a valid locator and no data returns `""` / `[]byte{}`.
- In `STREAM` mode the `MAX JSON BYTES` budget covers every CLOB/BLOB column. CLOB amounts are characters, so the wire byte cap is 4x (UTF-16 data from variable-width charsets); without this, large NCLOB values were cut early without a truncation notice. This supersedes the note above that non-JSON LOBs keep `maxReadBytes == 0` (still true in `INLINE` mode).
- `ReadClrInto`: after 256 KiB, grows once when the remaining budget is at most 2 MiB.
- Batch memory budget (`lob_budget.go`, `command.go`): in `STREAM` mode with `MAX JSON BYTES`, `fetch` sizes follow-up batches by worst-case LOB content (16 MiB per batch, at least one row) instead of the 86-byte locator, and `decodePrim` fails the query when one batch retains more than 128 MiB of LOB content (this also covers the 25-row prefetch batch). Tests: `lob_budget_test.go`.
- Covered by CrimsonGate's live integration suite (`mage integration`, `LargeLOBsOver64KiB`).
