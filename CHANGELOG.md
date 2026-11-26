# Changelog

All releases are **beta** (not yet stable). Versions follow `MAJOR.MINOR.PATCH-beta`; the matching
custom Grafana image is `harbor.../grafana-custom:<grafana>-crimsongate-<MAJOR.MINOR.PATCH>`.

## Unreleased

- E2E tests rewritten for CrimsonGate's config and query editors (connection fields, connection-type switching, Save & test validation error, builder/code modes); they no longer need an Oracle database, so they run in CI against every Grafana version in the matrix.
- go-ora: `getStrConv` returns an error instead of a nil converter; the vendored upstream `TestEncodeValue` is deterministic (fixed time zone) and its stale TIMESTAMP expectations are skipped.
- Repository hygiene: local AI-assistant files (`.claude/`, `.codex/`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`) are no longer tracked and are git-ignored; authoring-tool headers removed from sources and test data.

## 0.2.3-beta (2026-11-26)

- Fix: picking a column and an aggregation (e.g. COUNT) after selecting a table crashed the editor (`Cannot read properties of undefined (reading 'map')`). The default builder SQL now matches plugin-ui's shape (one empty column and one empty group-by), and queries saved by 0.2.2-beta are repaired when opened.

- Repository is now data source only: the custom Grafana image tooling (`Dockerfile`, `scripts/build-grafana-custom.sh`, catalog plugin bundling) moved to a separate repository.
- README rewritten for installing CrimsonGate in any Grafana (CLI, manual, Docker, Kubernetes/offline), Oracle read-only user, configuration, provisioning and macros.
- Release workflow publishes `-beta` tags as GitHub pre-releases.
- Development provisioning example uses real CrimsonGate settings.

## 0.2.2-beta (2026-11-26)

- Visual builder: picking a table now immediately builds `SELECT * ... FETCH FIRST 50 ROWS ONLY` (ROWNUM on 11g), like Grafana's core SQL data sources. plugin-ui clears the SQL on table change and only rebuilt it after a column edit, so 0.2.1 still showed "No data".
- `LICENSE` copyright filled in; `NOTICE` added (go-ora MIT, trademark disclaimer).

## 0.2.1-beta (2026-11-26)

- Visual builder: a picked table with no column yet now queries `SELECT *` instead of sending empty SQL (which silently showed "No data"). Image `0.2.1`.
- Plugin version set to `0.2.1-beta` (was the placeholder `1.0.0`).

## 0.2.0-beta (2026-11-26)

- Image build v2 (grafana-custom `0.2.0`): `build-grafana-custom.sh [mode] <grafana-version> [plugin[@version] ...]` bundles official catalog plugins for offline servers (`scripts/resolve-plugins.py`: compatibility check against `grafanaDependency`, SHA-256 verification, `plugins.lock`; default list `plugins/default.txt`). Fix `push`: no more nested OCI index (`crane push` without `--index`) and platform entries must be plain image manifests.

## 0.1.1-beta (2026-11-26)

- Visual builder: the Schema dropdown lists every schema the read-only user can access (it showed only the login user's schema).

## 0.1.0-beta (2026-11-26)

- Initial release of the CrimsonGate Oracle Database datasource plugin (`crimsongate-datasource`) for Grafana 13.3+.
- Add multi-arch (`linux/amd64`, `linux/arm64`) custom Grafana `13.3.2` image build (`Dockerfile`, `.dockerignore`, and `scripts/build-grafana-custom.sh`) bundling `crimsongate-datasource` under `/usr/share/grafana/data/plugins-bundled`.
- Vendored go-ora with bounded CLR/LOB reads and bad-connection handling on malformed wire data; numeric query-format fallback, Oracle identifier quoting and fail-closed visual-builder WHERE.
