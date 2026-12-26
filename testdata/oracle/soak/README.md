# CrimsonGate 72-Hour Soak & Smoke Test Harness

Self-contained Grafana + Oracle soak configuration and telemetry sampler for `crimsongate-datasource`.

## What This Harness Provisions

When layered on top of the root `docker-compose.yaml`, `docker-compose.soak.yaml` mounts:

- **Demo dashboard** (`testdata/oracle/dashboards/crimsongate-demo.json`): overview stat panels, `$__timeGroupAlias` + `$__timeFilter` time series on `CG_METRICS.SERVER_METRICS`, `CG_SALES` / `CG_HR` tables, and SQL template variables (`__text` / `__value` + `$__searchFilter`).
- **24-panel soak dashboard** (`crimsongate-soak.json`): `10s` auto-refresh dashboard exercising macros (`$__timeFilter`, `$__timeGroup`, `$__timeGroupAlias`, `$__timeFrom`, `$__timeTo`, `$__interval`), template variables, joins, aggregates, and `TYPE_ZOO` scalar/Unicode/temporal columns (excluding `CG_METRICS.SLOW_QUERY` and heavy LOB loops).
- **Provisioned alerting** (`alerting.yml` + `datasources-soak.yml`): 1-minute backend alert rule on `CG_METRICS.SERVER_METRICS` routing notifications to `http://alert-webhook:8080/alerts`.
- **Telemetry sampler** (`sample-soak.sh`): records `gpx_crimsongate*` RSS (kB), plugin PIDs/panics, Grafana `/metrics` Go heap & goroutine counts, `/api/ds/query` round-trip latency, container error log counts, and webhook delivery counts to `~/.cache/crimsongate/soak/<run-id>/{samples.jsonl,samples.csv,meta.json}` without logging credentials.
- **Accelerated soak runner** (`soak-runner.py`): headless load generator executing all 24 panels from `crimsongate-soak.json` directly against `/api/ds/query` (~24 q/s, bounded concurrency) with rotating fault injection (`kill_session`, `restart_oracle`, `idle_window`, `large_lob`, `cancel_timeout`) and `<=60s` recovery verification.
- **Trend analyzer** (`analyze-soak.py`): computes post-warmup RSS linear slope (MB/h), PID/panic stability, goroutine return-to-baseline, hourly p50/p95/p99 latency drift, fault coverage/recovery, and alert webhook activity, outputting a Markdown report and PASS/FAIL exit code.

## Prerequisites

1. Build frontend + Linux backend plugin binaries into `dist/`:
   ```bash
   npm run build
   mage -v build:linux build:linuxARM64
   ```
2. Ensure repository-root `.env` exists (`chmod 600 .env`) with `ORACLE_PASSWORD`, `CG_PASSWORD`, and `RO_PASSWORD` populated (see `testdata/oracle/.env.example`).
3. Validate the merged Compose configuration safely without printing `.env` values:
   ```bash
   docker compose -f docker-compose.yaml -f testdata/oracle/soak/docker-compose.soak.yaml config --quiet
   ```

## Short Smoke Test (2–3 Minutes)

```bash
# 1. Start Grafana, Oracle Free (seeded automatically), and the local alert webhook
docker compose -f docker-compose.yaml -f testdata/oracle/soak/docker-compose.soak.yaml \
  --profile oracle-free --profile alert-webhook up -d

# 2. Wait for Oracle fixture readiness
./testdata/oracle/verify-container.sh oracle-free

# 3. Take a single immediate telemetry snapshot
./testdata/oracle/soak/sample-soak.sh --once --run-id smoke-once

# 4. Or run a 2-minute smoke loop sampling every 15 seconds
./testdata/oracle/soak/sample-soak.sh --interval 15 --duration 2m --run-id smoke-2m
```

Open `http://127.0.0.1:3000/dashboards` (folder **CrimsonGate**) to inspect **CrimsonGate Oracle Demo** and **CrimsonGate 72h Soak (24 Panels)** with `10s` auto-refresh active.

## Full 72-Hour Soak Run

> **Note:** `02_data.sql` seeds `CG_METRICS.SERVER_METRICS` for the 7 days preceding database initialization, so a 72-hour run stays within the seeded window when started on a freshly loaded container.

```bash
# 1. Launch the stack with the soak overlay
docker compose -f docker-compose.yaml -f testdata/oracle/soak/docker-compose.soak.yaml \
  --profile oracle-free --profile alert-webhook up -d

# 2. Start the 72h background sampler (60s interval -> 4,320 samples)
mkdir -p ~/.cache/crimsongate/soak
nohup ./testdata/oracle/soak/sample-soak.sh \
  --interval 60 \
  --duration 72h \
  --run-id soak-72h-$(date -u +%Y%m%dT%H%M%SZ) \
  > ~/.cache/crimsongate/soak/sampler.stdout.log 2>&1 &

# 3. Keep the 24-panel soak dashboard open in a headless or local browser tab if UI polling is also desired:
#    http://127.0.0.1:3000/d/crimsongate-soak/crimsongate-72h-soak?orgId=1&refresh=10s
```

### Pass Criteria Checklist

- `plugin_rss_kb` plateaus without unbounded linear growth over 72h.
- `grafana_goroutines` and `plugin_procs` remain stable (no plugin crash/respawn churn).
- `query_status` stays `ok` with stable `query_latency_ms` p95/p99.
- `plugin_errors` stays `0` across samples.
- `webhook_events` increments as the 1-minute alert rule evaluates.

## Teardown

```bash
docker compose -f docker-compose.yaml -f testdata/oracle/soak/docker-compose.soak.yaml \
  --profile oracle-free --profile alert-webhook stop
```

## Silently dropped connections (firewall / NAT timeout)

`blackhole_proxy.py` sits between the plugin and Oracle and can stop forwarding without
closing the sockets, which `docker pause` does not imitate (the kernel still sends ACKs).
Run it on the compose network (`python:3.12-alpine`, service name `bhproxy`), point a
datasource at it, and drive it through the control port:

| Call | Effect |
| --- | --- |
| `POST /freeze` | existing connections go silent, new ones work |
| `POST /freeze-all` | new connections are also accepted and never answered |
| `POST /heal` | new connections work again; frozen ones stay dead |
| `GET /stats` | open and frozen connection counts |

`PROXY_TARGET` (default `oracle`), `PROXY_PORTS` (default `1521,2484`) and
`PROXY_CONTROL_PORT` (default `8090`) override the defaults. For TCPS give the proxy a
network alias that is listed in the server certificate (for example `oracle-xe11`).
Publish the control port on `127.0.0.1` only; it has no authentication.

Expected with 1.1.5: after `/freeze` and more than 5 s idle the next query succeeds within
about 6 s; used immediately, at most one query fails; after `/freeze-all` and `/heal` the
datasource recovers without a restart.

