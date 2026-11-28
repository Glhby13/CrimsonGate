# CrimsonGate Unified Alerting E2E Verification

Author / Agent: Antigravity

Automated end-to-end verification for CrimsonGate with Grafana Unified Alerting across **Grafana 10.4.7** and **Grafana 13.3.2+**.

## What `verify-alerting.sh` Tests

1. **Contact Point & Notification Policy Provisioning**:
   - Creates a temporary webhook contact point targeting `http://alert-webhook:8080/alerts` (using `X-Disable-Provenance: true` so rules and policies remain editable/removable).
   - Prepends a fast-evaluation notification policy route (`group_wait=2s`, `group_interval=2s`, `repeat_interval=10s`) scoped by a per-run label (`cg_e2e_run`).
   - Clears prior webhook events via `DELETE /alerts`.
2. **Rule 1 — Firing → Resolved**:
   - Evaluates `SELECT 100 AS val FROM DUAL` against threshold `> 50` and waits for a `firing` notification at the webhook receiver.
   - Updates the rule in place to `SELECT 0 AS val FROM DUAL` and waits for the `resolved` notification at the webhook receiver.
3. **Rule 2 — NoData (`noDataState=Alerting`)**:
   - Evaluates `SELECT 1 AS val FROM DUAL WHERE 1=0` (0 rows) with `noDataState=Alerting` and verifies Grafana's Unified Alerting state API (`/api/prometheus/grafana/api/v1/rules`) and webhook notifications.
4. **Rule 3 — Query Error (`execErrState=Error`)**:
   - Evaluates an invalid table query (`SELECT val FROM CG_METRICS.NONEXISTENT_ALERT_TABLE_E2E`) and verifies Grafana's Unified Alerting state API reports `health=error` / `DatasourceError` (plus webhook delivery).
5. **Cleanup**:
   - Always deletes temporary alert rules, restores the original notification policy tree, removes the temporary contact point and folder on exit (`trap`), and never prints datasource secrets.

## Prerequisites

From the repository root (`CrimsonGate/`), ensure an Oracle profile, Grafana, and the `alert-webhook` profile are running:

```sh
docker compose --profile oracle-free --profile alert-webhook up -d grafana oracle-free alert-webhook
```

## Usage

```sh
# Default endpoints (Grafana http://127.0.0.1:3000, webhook http://127.0.0.1:8088)
./testdata/oracle/alerting/verify-alerting.sh

# Explicit URLs or datasource UID
./testdata/oracle/alerting/verify-alerting.sh \
  --grafana-url http://127.0.0.1:3000 \
  --webhook-url http://127.0.0.1:8088 \
  --ds-uid <datasource-uid>
```

### Environment Variables

- `GRAFANA_URL` (default `http://127.0.0.1:3000`)
- `WEBHOOK_URL` (default `http://127.0.0.1:8088`)
- `WEBHOOK_TARGET_URL` (default `http://alert-webhook:8080/alerts`, reachable from inside the Grafana container)
- `DS_UID` (optional; auto-detects the first `crimsongate-datasource` instance when omitted)
- `GRAFANA_USER` / `GRAFANA_PASSWORD` (optional; used via temporary `0600` netrc file only when anonymous auth is disabled)
- `POLL_TIMEOUT` (default `90` seconds per state transition)
