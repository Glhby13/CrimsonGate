// Author / Agent: Codex
//
// Package plugin implements CrimsonGate's pure-Go Oracle datasource backend.
//
// The implementation uses Grafana SDK lifecycle, nullable fields and bounded
// long-to-wide conversion directly instead of sqlds: Oracle needs its own macro
// lexer, per-physical-connection initialization, secure TCPS setup and metadata
// resource contract. SQL is executed with the configured database user's rights;
// provision a dedicated account with SELECT privileges and no write/DDL grants.
// Query cancellation, row/cell budgets and one-MiB cell output caps apply.
//
// CrimsonGate vendors a minimally patched github.com/sijms/go-ora/v2 v2.9.0 in
// third_party/go-ora (see third_party/go-ora/PATCHES.md) to advertise
// O9LOGON_LONG_PASSWORD (passwords > 30 bytes on Oracle 12.2+/23ai/26ai) and
// expose native JSON columns as "JSON" without 32 KiB inline LOB truncation.
// Because go-ora v2 does not advertise binary OSON, Oracle 21c+/23ai/26ai sends
// native JSON as UTF-8 text inside OCIBlobLocator, which readFrame decodes as a
// capped string; if a server still emits raw binary TNSType(119), safeError
// advises JSON_SERIALIZE(column RETURNING CLOB). Native BOOLEAN is decoded
// through TNSType(252) or NUMBER depending on server capability negotiation.
// Actual server compatibility and TCPS/wallet operation require integration
// testing on the intended Oracle versions; unit tests cannot establish these
// properties.
//
// CRIMSONGATE_TEST_DSNS enables integration tests with semicolon-separated
// go-ora URLs. Never log or commit that environment variable. Seeded metrics are
// expected in CG_METRICS.SERVER_METRICS with ts, host, cpu and mem columns.
package plugin
