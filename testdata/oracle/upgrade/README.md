# CrimsonGate Upgrade Path Verification (`v0.2.3-beta` → Current `dist/`)

Author / Agent: Antigravity

Automated end-to-end verification proving that an existing Grafana deployment running **CrimsonGate `v0.2.3-beta`** can upgrade in place to the current local `dist/` build **without modifying Grafana's SQLite database (`grafana.db`) or re-saving datasources or dashboards**.

## What `verify-upgrade.sh` Tests

1. **Release Download & Checksum**:
   - Downloads `crimsongate-datasource-0.2.3-beta.zip` (and `.sha256`) from GitHub release `v0.2.3-beta` via `gh release download` into `~/.cache/crimsongate/upgrade-test/releases/v0.2.3-beta/` and verifies the SHA-256 digest.
2. **Phase A (`v0.2.3-beta`)**:
   - Starts an isolated temporary Grafana container (default `grafana/grafana-enterprise:13.3.2`, since `v0.2.3-beta` declares `grafanaDependency >=13.0.0`) attached to the existing CrimsonGate Docker network with persistent `/var/lib/grafana` storage in `~/.cache/crimsongate/upgrade-test/data/`.
   - Creates a `crimsongate-datasource` pointing to `oracle:1521/FREEPDB1` as `GRAFANA_RO` using `RO_PASSWORD` from `.env` (never echoed or written to stdout/logs).
   - Imports [`legacy-dashboard-v0.2.3.json`](./legacy-dashboard-v0.2.3.json) via `/api/dashboards/db` containing all `v0.2.3-beta` query shapes:
     - **Panel A**: Code-mode `"time_series"` query using `$__timeFilter(ts)`.
     - **Panel B**: Visual builder `"table"` query (`dataset`, `table`, `sql.columns`, `sql.whereJsonTree`, `sql.orderBy`, `sql.limit`).
     - **Panel C**: Legacy numeric `@grafana/plugin-ui` `format: 0` (Timeseries).
     - **Panel D**: Legacy numeric `@grafana/plugin-ui` `format: 1` (Table).
     - **Variables**: Structured `OracleVariableQueryEditor-VariableQuery` (`$host`) and legacy raw-string variable query (`$city_legacy`).
   - Executes every saved panel and variable query through `/api/ds/query` and verifies `HTTP 200` + non-empty data frames.
3. **Phase B (In-Place Upgrade to Local `dist/`)**:
   - Stops the temporary container, swaps `~/.cache/crimsongate/upgrade-test/plugins/crimsongate-datasource` with the local `dist/` build **without touching `grafana.db`**, and restarts Grafana.
   - Asserts `/api/plugins/crimsongate-datasource/settings` reports the upgraded version from `dist/plugin.json`.
   - Asserts both the datasource `version` and dashboard `version` in SQLite are unchanged (confirming zero re-saves).
   - Re-runs datasource health check (`/health`), `/resources/schemas`, and the exact saved dashboard & variable queries via `/api/ds/query`, asserting `PASS` on all checks.
4. **Cleanup**:
   - Always removes the temporary Grafana container and temporary working files via `trap`.

## Prerequisites

1. Build `dist/` locally (e.g. `npm run build && mage -v buildAll` or existing `dist/`).
2. Ensure the Oracle service (`oracle-free`) is running and seeded on the Compose network:
   ```sh
   docker compose --profile oracle-free up -d oracle-free
   ```
3. Ensure `.env` in the repository root defines `RO_PASSWORD` (or export `RO_PASSWORD` in your shell) and `gh` CLI is authenticated for `Glhby13/CrimsonGate`.

## Usage

```sh
# Default (Grafana 13.3.2 against oracle:1521/FREEPDB1)
./testdata/oracle/upgrade/verify-upgrade.sh

# Custom Grafana version (>=13.0.0) or network
GRAFANA_VERSION=13.3.2 ./testdata/oracle/upgrade/verify-upgrade.sh --network crimsongate_default
```
