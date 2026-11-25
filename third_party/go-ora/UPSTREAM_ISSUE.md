# Upstream Issue / Comment Drafts for `sijms/go-ora`

> Drafts only — do not post automatically without maintainer review.

---

## 1. Confirmation comment for existing issue #774 / PR #775 (`O9LOGON_LONG_PASSWORD`)

Upstream already tracks the >30-character password `ORA-01017` bug in:
- Issue: https://github.com/sijms/go-ora/issues/774
- PR: https://github.com/sijms/go-ora/pull/775

Suggested comment on PR #775:

> Confirmed this one-byte change (`CompileTimeCaps[4]`: `106` -> `234` / `0xEA` in `v2/data_type_nego.go`) against Oracle AI Database 26ai Free (`23.26.4`, `FREEPDB1`, `11G 12C` password_versions):
>
> - 16-char password: OK (both unpatched v2.9.0 and patched)
> - 30-char password: OK (both unpatched v2.9.0 and patched)
> - 38-char password: `ORA-01017` on v2.9.0 -> OK with `CompileTimeCaps[4] = 234`
>
> Would love to see PR #775 merged and included in a `v2.9.1` release so `v2` users do not need a local `replace` fork.

---

## 2. Draft issue for `v2` native `JSON` (`IsJson`) metadata & >32 KiB inline truncation

**Title:** `v2: native JSON columns report "OCIBlobLocator" in ColumnTypeDatabaseTypeName and truncate silently above 32 KiB in INLINE LOB mode`

**Body:**

### Summary

On Oracle 23ai/26ai (where `go-ora/v2` does not advertise OSON, so the server serializes native `JSON` columns and `JSON(...)` / `JSON_OBJECT(... RETURNING JSON)` expressions as UTF-8 JSON text inside `OCIBlobLocator` with `uds_flags & 0x500` -> `col.IsJson = true`):

1. `ResultSet.ColumnTypeDatabaseTypeName(index)` returns `"OCIBlobLocator"` instead of `"JSON"`, so `database/sql` callers cannot distinguish UTF-8 JSON text from arbitrary binary `BLOB` columns.
2. In default `LOB FETCH=INLINE` mode, `command.go` (`writeDefine`) sets `col.MaxCharLen = 0x8000` (32 KiB) for `col.IsJson` columns, and `parameter.go` (`decodeColumnValue`) discards both the reported `size` (`GetInt(8, true, true)`) and the trailing LOB `locator` (`GetClr()`). As a result, any native `JSON` value larger than 32,768 bytes is silently truncated to 32,768 bytes (invalid JSON) with no error.

### Environment

- `github.com/sijms/go-ora/v2` v2.9.0
- Oracle AI Database 26ai Free (`23.26.4`, `FREEPDB1`)

### Repro

```sql
SELECT JSON_OBJECT('pad' VALUE
  TO_CLOB(RPAD('a', 4000, 'b')) || TO_CLOB(RPAD('a', 4000, 'b')) ||
  TO_CLOB(RPAD('a', 4000, 'b')) || TO_CLOB(RPAD('a', 4000, 'b')) ||
  TO_CLOB(RPAD('a', 4000, 'b')) || TO_CLOB(RPAD('a', 4000, 'b')) ||
  TO_CLOB(RPAD('a', 4000, 'b')) || TO_CLOB(RPAD('a', 4000, 'b')) ||
  TO_CLOB(RPAD('a', 4000, 'b')) || TO_CLOB(RPAD('a', 4000, 'b'))
  RETURNING JSON) AS j FROM dual;
```

- Unpatched `v2.9.0`: `rows.ColumnTypes()[0].DatabaseTypeName()` is `"OCIBlobLocator"`, and `rows.Scan(&raw)` returns 32,768 bytes (`json.Valid(raw) == false`, `err == nil`).
- Expected: `DatabaseTypeName()` is `"JSON"`, and `rows.Scan(&raw)` returns all 40,010 bytes (`json.Valid(raw) == true`).

### Proposed Fix

1. In `v2/result_set.go` (`ColumnTypeDatabaseTypeName`), return `"JSON"` when `(*resultSet.cols)[index].IsJson` is true.
2. In `v2/parameter.go` (`decodeColumnValue`), capture `size` and `locator`; when `par.DataType == OCIBlobLocator && par.IsJson && size > len(par.BValue) && len(locator) > 0`, set `par.oPrimValue` to a `Lob` using `locator` (and append temporary LOB locators to `*temporaryLobs`) so `decodePrim` fetches the full payload after row decoding.
