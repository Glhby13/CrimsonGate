#!/usr/bin/env python3
"""CrimsonGate accelerated soak load generator + fault injector + sampler orchestrator.

Exercises all 24 panels from crimsongate-soak.json at a configurable target QPS
with bounded concurrency directly against Grafana's /api/ds/query (no browser),
periodically injects rotating faults (kill_session, restart_oracle, idle_window,
large_lob, cancel_timeout), verifies <=60s recovery after every fault, and runs
sample-soak.sh in parallel.

Outputs (under ~/.cache/crimsongate/soak/<run-id>/):
  - run_meta.json
  - samples.jsonl / samples.csv (from sample-soak.sh)
  - load_minutes.jsonl
  - load_hours.jsonl
  - faults.jsonl
"""

import argparse
import concurrent.futures
import json
import math
import os
import re
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple


FAULT_SEQUENCE = [
    "kill_session",
    "restart_oracle",
    "idle_window",
    "large_lob",
    "cancel_timeout",
]


def utc_now() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_duration(raw: str) -> int:
    m = re.match(r"^(\d+)([smhd]?)$", raw.strip())
    if not m:
        raise argparse.ArgumentTypeError(f"Invalid duration: {raw}")
    val = int(m.group(1))
    unit = m.group(2) or "s"
    mult = {"s": 1, "m": 60, "h": 3600, "d": 86400}[unit]
    return val * mult


def percentile(sorted_vals: List[float], p: float) -> float:
    if not sorted_vals:
        return 0.0
    if len(sorted_vals) == 1:
        return round(sorted_vals[0], 2)
    idx = (len(sorted_vals) - 1) * (p / 100.0)
    lo = math.floor(idx)
    hi = math.ceil(idx)
    if lo == hi:
        return round(sorted_vals[lo], 2)
    frac = idx - lo
    return round(sorted_vals[lo] + (sorted_vals[hi] - sorted_vals[lo]) * frac, 2)


def git_head_sha(repo_dir: Path) -> str:
    try:
        out = subprocess.check_output(
            ["git", "-C", str(repo_dir), "rev-parse", "--short", "HEAD"],
            stderr=subprocess.DEVNULL,
            text=True,
            timeout=5,
        ).strip()
        return out or "unknown"
    except Exception:
        return "unknown"


class GrafanaClient:
    def __init__(self, base_url: str) -> None:
        self.base_url = base_url.rstrip("/")

    def _headers(self) -> Dict[str, str]:
        hdrs = {"Content-Type": "application/json"}
        tok = os.environ.get("GRAFANA_SERVICE_TOKEN", "").strip()
        if tok:
            hdrs["Authorization"] = f"Bearer {tok}"
        return hdrs

    def post_query(self, payload: Dict[str, Any], timeout: float = 20.0) -> Tuple[bool, float, str]:
        body = json.dumps(payload).encode("utf-8")
        req = urllib.request.Request(
            f"{self.base_url}/api/ds/query",
            data=body,
            headers=self._headers(),
            method="POST",
        )
        t0 = time.monotonic()
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                raw = resp.read()
                lat_ms = (time.monotonic() - t0) * 1000.0
                if resp.status != 200:
                    return False, lat_ms, f"http_{resp.status}"
                doc = json.loads(raw.decode("utf-8", errors="replace"))
                results = doc.get("results") if isinstance(doc, dict) else None
                if not isinstance(results, dict) or not results:
                    return False, lat_ms, "missing_results"
                for ref_id, res in results.items():
                    if isinstance(res, dict) and res.get("error"):
                        err = str(res.get("error"))[:120]
                        return False, lat_ms, f"ref_{ref_id}:{err}"
                return True, lat_ms, "ok"
        except urllib.error.HTTPError as exc:
            lat_ms = (time.monotonic() - t0) * 1000.0
            detail = f"http_{exc.code}"
            try:
                err_body = exc.read().decode("utf-8", errors="replace")[:140]
                if err_body:
                    detail = f"{detail}:{err_body}"
            except Exception:
                pass
            return False, lat_ms, detail
        except Exception as exc:
            lat_ms = (time.monotonic() - t0) * 1000.0
            return False, lat_ms, f"{type(exc).__name__}:{str(exc)[:100]}"

    def query_values(self, ds_uid: str, raw_sql: str) -> List[str]:
        now_ms = int(time.time() * 1000)
        from_ms = now_ms - 7 * 86400 * 1000
        payload = {
            "from": str(from_ms),
            "to": str(now_ms),
            "queries": [
                {
                    "refId": "V",
                    "datasource": {"type": "crimsongate-datasource", "uid": ds_uid},
                    "format": "table",
                    "rawSql": raw_sql,
                }
            ],
        }
        req = urllib.request.Request(
            f"{self.base_url}/api/ds/query",
            data=json.dumps(payload).encode("utf-8"),
            headers=self._headers(),
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=20) as resp:
            doc = json.loads(resp.read().decode("utf-8", errors="replace"))
        vals: List[str] = []
        frames = doc.get("results", {}).get("V", {}).get("frames", [])
        for fr in frames:
            fields = fr.get("schema", {}).get("fields", [])
            columns = fr.get("data", {}).get("values", [])
            val_idx = 0
            for idx, fld in enumerate(fields):
                if fld.get("name") == "__value":
                    val_idx = idx
                    break
            if val_idx < len(columns):
                for item in columns[val_idx]:
                    if item is not None:
                        vals.append(str(item))
        return vals


def sql_quote_list(values: List[str]) -> str:
    escaped = ["'" + v.replace("'", "''") + "'" for v in values]
    return ",".join(escaped) if escaped else "''"


def load_panel_queries(
    dashboard_path: Path, client: GrafanaClient, ds_uid: str
) -> List[Dict[str, Any]]:
    doc = json.loads(dashboard_path.read_text(encoding="utf-8"))
    var_map: Dict[str, str] = {}
    for var in doc.get("templating", {}).get("list", []):
        if var.get("type") != "query":
            continue
        name = var.get("name", "")
        q = var.get("query")
        raw_sql = q.get("rawSql", "") if isinstance(q, dict) else str(q or "")
        if not name or not raw_sql:
            continue
        resolved_sql = raw_sql.replace("$__searchFilter", "'%'")
        vals = client.query_values(ds_uid, resolved_sql)
        var_map[name] = sql_quote_list(vals)

    queries: List[Dict[str, Any]] = []
    for panel in doc.get("panels", []):
        pid = panel.get("id")
        title = panel.get("title", f"panel-{pid}")
        for tg in panel.get("targets", []):
            sql = tg.get("rawSql", "")
            if not sql:
                continue
            sql = sql.replace("$__interval", "'1h'")
            for k, v in var_map.items():
                sql = sql.replace(f"${{{k}}}", v).replace(f"${k}", v)
            queries.append(
                {
                    "panel_id": pid,
                    "title": title,
                    "format": tg.get("format", "table"),
                    "rawSql": sql,
                }
            )
    if not queries:
        raise RuntimeError(f"No panel queries loaded from {dashboard_path}")
    return queries


class SoakRunner:
    def __init__(self, args: argparse.Namespace) -> None:
        self.args = args
        self.repo_dir = Path(args.repo_dir).resolve()
        self.out_dir = Path(args.out_dir).expanduser().resolve() / args.run_id
        self.out_dir.mkdir(parents=True, exist_ok=True)
        os.chmod(self.out_dir, 0o700)

        self.client = GrafanaClient(args.grafana_url)
        self.stop_event = threading.Event()
        self.load_paused = threading.Event()
        self.fault_window_lock = threading.Lock()
        self.fault_window_until = 0.0
        self.active_fault_name: Optional[str] = None

        self.stats_lock = threading.Lock()
        self.start_mono = time.monotonic()
        self.start_utc = utc_now()
        self.min_bucket = self._new_bucket(0)
        self.hour_bucket = self._new_bucket(0)

        self.min_file = self.out_dir / "load_minutes.jsonl"
        self.hour_file = self.out_dir / "load_hours.jsonl"
        self.faults_file = self.out_dir / "faults.jsonl"
        self.meta_file = self.out_dir / "run_meta.json"
        self.sampler_proc: Optional[subprocess.Popen[bytes]] = None

    @staticmethod
    def _new_bucket(index: int) -> Dict[str, Any]:
        return {
            "index": index,
            "count": 0,
            "ok": 0,
            "clean_errors": 0,
            "fault_window_errors": 0,
            "latencies": [],
            "error_samples": [],
        }

    def in_fault_window(self) -> bool:
        with self.fault_window_lock:
            return self.active_fault_name is not None or time.monotonic() < self.fault_window_until

    def set_fault_window(self, name: Optional[str], grace_sec: float = 0.0) -> None:
        with self.fault_window_lock:
            self.active_fault_name = name
            if grace_sec > 0:
                self.fault_window_until = max(self.fault_window_until, time.monotonic() + grace_sec)

    def _flush_bucket(self, bucket: Dict[str, Any], path: Path, kind: str) -> None:
        if bucket["count"] == 0 and kind == "hour":
            pass
        lats = sorted(bucket["latencies"])
        rec = {
            "timestamp_utc": utc_now(),
            "elapsed_sec": int(time.monotonic() - self.start_mono),
            f"{kind}_index": bucket["index"],
            "count": bucket["count"],
            "ok": bucket["ok"],
            "clean_errors": bucket["clean_errors"],
            "fault_window_errors": bucket["fault_window_errors"],
            "p50_ms": percentile(lats, 50),
            "p95_ms": percentile(lats, 95),
            "p99_ms": percentile(lats, 99),
            "max_ms": round(lats[-1], 2) if lats else 0.0,
            "error_samples": bucket["error_samples"][:5],
        }
        with path.open("a", encoding="utf-8") as fh:
            fh.write(json.dumps(rec, separators=(",", ":")) + "\n")

    def record_result(self, ok: bool, lat_ms: float, detail: str, panel_id: Any) -> None:
        elapsed = time.monotonic() - self.start_mono
        min_idx = int(elapsed // 60)
        hour_idx = int(elapsed // 3600)
        in_fault = self.in_fault_window()

        with self.stats_lock:
            if min_idx > self.min_bucket["index"]:
                self._flush_bucket(self.min_bucket, self.min_file, "minute")
                self.min_bucket = self._new_bucket(min_idx)
            if hour_idx > self.hour_bucket["index"]:
                self._flush_bucket(self.hour_bucket, self.hour_file, "hour")
                self.hour_bucket = self._new_bucket(hour_idx)

            for b in (self.min_bucket, self.hour_bucket):
                b["count"] += 1
                if ok:
                    b["ok"] += 1
                    b["latencies"].append(lat_ms)
                else:
                    if in_fault:
                        b["fault_window_errors"] += 1
                    else:
                        b["clean_errors"] += 1
                        if len(b["error_samples"]) < 5:
                            b["error_samples"].append(f"p{panel_id}:{detail}")

    def flush_all(self) -> None:
        with self.stats_lock:
            if self.min_bucket["count"] > 0:
                self._flush_bucket(self.min_bucket, self.min_file, "minute")
                self.min_bucket = self._new_bucket(self.min_bucket["index"] + 1)
            if self.hour_bucket["count"] > 0:
                self._flush_bucket(self.hour_bucket, self.hour_file, "hour")
                self.hour_bucket = self._new_bucket(self.hour_bucket["index"] + 1)

    def probe_recovery(self, max_wait_sec: float = 90.0) -> Tuple[bool, float, str]:
        t0 = time.monotonic()
        last_detail = "timeout"
        while time.monotonic() - t0 <= max_wait_sec and not self.stop_event.is_set():
            now_ms = int(time.time() * 1000)
            payload = {
                "from": str(now_ms - 7 * 86400 * 1000),
                "to": str(now_ms),
                "queries": [
                    {
                        "refId": "R",
                        "datasource": {
                            "type": "crimsongate-datasource",
                            "uid": self.args.datasource_uid,
                        },
                        "format": "table",
                        "rawSql": "SELECT COUNT(*) AS cnt FROM CG_METRICS.SERVER_METRICS",
                    }
                ],
            }
            ok, _, detail = self.client.post_query(payload, timeout=10.0)
            if ok:
                return True, round(time.monotonic() - t0, 2), "ok"
            last_detail = detail
            time.sleep(1.5)
        return False, round(time.monotonic() - t0, 2), last_detail

    def run_fault(self, fault_type: str, seq: int) -> None:
        started_utc = utc_now()
        t0 = time.monotonic()
        detail = "ok"
        status = "ok"
        recovery_sec = 0.0

        print(f"[{started_utc}] FAULT #{seq} START: {fault_type}", flush=True)
        try:
            if fault_type == "kill_session":
                self.set_fault_window("kill_session")
                sql = (
                    "SET HEADING OFF FEEDBACK OFF VERIFY OFF\n"
                    "ALTER SESSION SET CONTAINER = FREEPDB1;\n"
                    "BEGIN\n"
                    "  FOR r IN (SELECT sid, serial# FROM v$session WHERE username = 'GRAFANA_RO') LOOP\n"
                    "    BEGIN\n"
                    "      EXECUTE IMMEDIATE 'ALTER SYSTEM KILL SESSION ''' || r.sid || ',' || r.serial# || ''' IMMEDIATE';\n"
                    "    EXCEPTION WHEN OTHERS THEN NULL;\n"
                    "    END;\n"
                    "  END LOOP;\n"
                    "END;\n"
                    "/\n"
                    "EXIT;\n"
                )
                proc = subprocess.run(
                    ["docker", "exec", "-i", self.args.oracle_container, "sqlplus", "-S", "/", "as", "sysdba"],
                    input=sql,
                    text=True,
                    capture_output=True,
                    timeout=30,
                )
                if proc.returncode != 0:
                    status = "inject_error"
                    detail = (proc.stderr or proc.stdout).strip()[:160]
                ok_rec, recovery_sec, rec_detail = self.probe_recovery(90.0)
                if not ok_rec:
                    status = "recovery_failed"
                    detail = rec_detail
                self.set_fault_window(None, grace_sec=10.0)

            elif fault_type == "restart_oracle":
                self.set_fault_window("restart_oracle")
                subprocess.run(
                    ["docker", "restart", self.args.oracle_container],
                    check=True,
                    capture_output=True,
                    timeout=120,
                )
                # Wait for container healthy (up to 180s)
                wait_start = time.monotonic()
                healthy = False
                while time.monotonic() - wait_start < 180 and not self.stop_event.is_set():
                    out = subprocess.check_output(
                        [
                            "docker",
                            "inspect",
                            "-f",
                            "{{.State.Health.Status}}",
                            self.args.oracle_container,
                        ],
                        text=True,
                        timeout=10,
                    ).strip()
                    if out == "healthy":
                        healthy = True
                        break
                    time.sleep(2.0)
                if not healthy:
                    status = "container_unhealthy"
                    detail = "oracle container did not reach healthy within 180s"
                # Measure plugin recovery AFTER Oracle is back healthy
                ok_rec, recovery_sec, rec_detail = self.probe_recovery(90.0)
                if not ok_rec:
                    status = "recovery_failed"
                    detail = rec_detail
                self.set_fault_window(None, grace_sec=12.0)

            elif fault_type == "idle_window":
                self.load_paused.set()
                try:
                    idle_end = time.monotonic() + self.args.idle_duration
                    while time.monotonic() < idle_end and not self.stop_event.is_set():
                        time.sleep(min(2.0, max(0.1, idle_end - time.monotonic())))
                finally:
                    self.load_paused.clear()
                if self.stop_event.is_set():
                    status = "stopped_at_run_end"
                    detail = "run duration ended during idle window"
                else:
                    ok_rec, recovery_sec, rec_detail = self.probe_recovery(60.0)
                    if not ok_rec:
                        status = "recovery_failed"
                        detail = rec_detail

            elif fault_type == "large_lob":
                now_ms = int(time.time() * 1000)
                payload = {
                    "from": str(now_ms - 7 * 86400 * 1000),
                    "to": str(now_ms),
                    "queries": [
                        {
                            "refId": "L",
                            "datasource": {
                                "type": "crimsongate-datasource",
                                "uid": self.args.datasource_uid,
                            },
                            "format": "table",
                            "rawSql": (
                                "SELECT id, RPAD(TO_CLOB('X'), 131072, 'Y') AS big_clob, "
                                "clob_value, nclob_value, blob_value "
                                "FROM CG_METRICS.TYPE_ZOO WHERE id = 1"
                            ),
                        }
                    ],
                }
                ok_lob, lob_ms, lob_detail = self.client.post_query(payload, timeout=30.0)
                if not ok_lob:
                    status = "fault_query_failed"
                    detail = lob_detail
                else:
                    detail = f"lob_ok_{lob_ms:.1f}ms"
                ok_rec, recovery_sec, rec_detail = self.probe_recovery(60.0)
                if not ok_rec:
                    status = "recovery_failed"
                    detail = rec_detail

            elif fault_type == "cancel_timeout":
                now_ms = int(time.time() * 1000)
                payload = {
                    "from": str(now_ms - 7 * 86400 * 1000),
                    "to": str(now_ms),
                    "queries": [
                        {
                            "refId": "S",
                            "datasource": {
                                "type": "crimsongate-datasource",
                                "uid": self.args.datasource_uid,
                            },
                            "format": "table",
                            "rawSql": "SELECT work_units FROM CG_METRICS.SLOW_QUERY",
                        }
                    ],
                }
                # Fire 3 concurrent slow queries with short 1.5s client timeout to trigger cancellation
                with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
                    futs = [pool.submit(self.client.post_query, payload, 1.5) for _ in range(3)]
                    cancelled = 0
                    for f in futs:
                        ok_s, _, _ = f.result()
                        if not ok_s:
                            cancelled += 1
                detail = f"aborted_{cancelled}_of_3"
                ok_rec, recovery_sec, rec_detail = self.probe_recovery(60.0)
                if not ok_rec:
                    status = "recovery_failed"
                    detail = rec_detail

        except Exception as exc:
            status = "exception"
            detail = f"{type(exc).__name__}:{str(exc)[:140]}"
            self.set_fault_window(None, grace_sec=5.0)
            self.load_paused.clear()

        rec = {
            "seq": seq,
            "fault_type": fault_type,
            "started_at_utc": started_utc,
            "ended_at_utc": utc_now(),
            "duration_sec": round(time.monotonic() - t0, 2),
            "recovery_sec": recovery_sec,
            "status": status,
            "detail": detail,
        }
        with self.faults_file.open("a", encoding="utf-8") as fh:
            fh.write(json.dumps(rec, separators=(",", ":")) + "\n")
        print(
            f"[{rec['ended_at_utc']}] FAULT #{seq} DONE: {fault_type} "
            f"status={status} recovery={recovery_sec}s detail={detail}",
            flush=True,
        )

    def fault_loop(self) -> None:
        next_fault = time.monotonic() + self.args.first_fault_delay
        seq = 0
        while not self.stop_event.is_set():
            now = time.monotonic()
            remaining_run = self.args.duration - (now - self.start_mono)
            if remaining_run <= 60:
                break
            if now >= next_fault:
                fault_type = FAULT_SEQUENCE[seq % len(FAULT_SEQUENCE)]
                seq += 1
                self.run_fault(fault_type, seq)
                next_fault = time.monotonic() + self.args.fault_interval
            else:
                self.stop_event.wait(min(2.0, max(0.2, next_fault - now)))

    def start_sampler(self) -> None:
        sampler_script = self.repo_dir / "testdata/oracle/soak/sample-soak.sh"
        cmd = [
            str(sampler_script),
            "--interval",
            str(self.args.sample_interval),
            "--duration",
            f"{self.args.duration}s",
            "--grafana-url",
            self.args.grafana_url,
            "--container",
            self.args.grafana_container,
            "--datasource-uid",
            self.args.datasource_uid,
            "--webhook-url",
            self.args.webhook_url,
            "--run-id",
            self.args.run_id,
            "--out-dir",
            str(Path(self.args.out_dir).expanduser().resolve()),
        ]
        log_path = self.out_dir / "sampler.stdout.log"
        log_fh = log_path.open("ab")
        self.sampler_proc = subprocess.Popen(cmd, stdout=log_fh, stderr=subprocess.STDOUT)

    def run(self) -> int:
        dashboard_path = self.repo_dir / "testdata/oracle/soak/crimsongate-soak.json"
        queries = load_panel_queries(dashboard_path, self.client, self.args.datasource_uid)
        meta = {
            "run_id": self.args.run_id,
            "git_sha": git_head_sha(self.repo_dir),
            "started_at_utc": self.start_utc,
            "duration_sec": self.args.duration,
            "target_qps": self.args.qps,
            "concurrency": self.args.concurrency,
            "fault_interval_sec": self.args.fault_interval,
            "idle_duration_sec": self.args.idle_duration,
            "sample_interval_sec": self.args.sample_interval,
            "panel_query_count": len(queries),
            "datasource_uid": self.args.datasource_uid,
            "status": "running",
        }
        self.meta_file.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
        print(
            f"[{self.start_utc}] Starting CrimsonGate soak run={self.args.run_id} "
            f"sha={meta['git_sha']} duration={self.args.duration}s qps={self.args.qps} "
            f"concurrency={self.args.concurrency} panels={len(queries)}",
            flush=True,
        )

        self.start_sampler()
        fault_thread = threading.Thread(target=self.fault_loop, daemon=True)
        fault_thread.start()

        interval = 1.0 / max(0.1, self.args.qps)
        in_flight_sem = threading.Semaphore(self.args.concurrency)

        def exec_one(q_item: Dict[str, Any]) -> None:
            try:
                now_ms = int(time.time() * 1000)
                payload = {
                    "from": str(now_ms - 7 * 86400 * 1000),
                    "to": str(now_ms),
                    "queries": [
                        {
                            "refId": "A",
                            "datasource": {
                                "type": "crimsongate-datasource",
                                "uid": self.args.datasource_uid,
                            },
                            "format": q_item["format"],
                            "rawSql": q_item["rawSql"],
                            "intervalMs": 3600000,
                            "maxDataPoints": 200,
                        }
                    ],
                }
                ok, lat_ms, detail = self.client.post_query(payload, timeout=20.0)
                self.record_result(ok, lat_ms, detail, q_item["panel_id"])
            finally:
                in_flight_sem.release()

        pool = concurrent.futures.ThreadPoolExecutor(max_workers=self.args.concurrency)
        q_idx = 0
        next_tick = time.monotonic()
        end_mono = self.start_mono + self.args.duration
        try:
            while not self.stop_event.is_set() and time.monotonic() < end_mono:
                if self.load_paused.is_set():
                    time.sleep(0.5)
                    next_tick = time.monotonic()
                    continue
                now = time.monotonic()
                if now < next_tick:
                    time.sleep(min(0.05, next_tick - now))
                    continue
                next_tick = max(next_tick + interval, now - interval)
                if in_flight_sem.acquire(timeout=0.5):
                    item = queries[q_idx % len(queries)]
                    q_idx += 1
                    pool.submit(exec_one, item)
        finally:
            self.stop_event.set()
            pool.shutdown(wait=True)
            fault_thread.join(timeout=15)
            self.flush_all()
            if self.sampler_proc and self.sampler_proc.poll() is None:
                self.sampler_proc.terminate()
                try:
                    self.sampler_proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    self.sampler_proc.kill()
            meta["ended_at_utc"] = utc_now()
            meta["elapsed_sec"] = int(time.monotonic() - self.start_mono)
            meta["status"] = "completed"
            self.meta_file.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
            print(f"[{meta['ended_at_utc']}] Soak run {self.args.run_id} finished.", flush=True)
        return 0


def main() -> int:
    p = argparse.ArgumentParser(description="CrimsonGate accelerated soak runner")
    p.add_argument("--run-id", default=datetime.now(timezone.utc).strftime("soak-%Y%m%dT%H%M%SZ"))
    p.add_argument("--duration", type=parse_duration, default=parse_duration("10h"))
    p.add_argument("--qps", type=float, default=24.0)
    p.add_argument("--concurrency", type=int, default=8)
    p.add_argument("--fault-interval", type=parse_duration, default=parse_duration("30m"))
    p.add_argument("--first-fault-delay", type=parse_duration, default=parse_duration("35m"))
    p.add_argument("--idle-duration", type=parse_duration, default=parse_duration("30m"))
    p.add_argument("--sample-interval", type=int, default=60)
    p.add_argument("--grafana-url", default="http://127.0.0.1:3000")
    p.add_argument("--grafana-container", default="crimsongate-datasource")
    p.add_argument("--oracle-container", default="crimsongate-oracle-free-1")
    p.add_argument("--datasource-uid", default="crimsongate-soak")
    p.add_argument("--webhook-url", default="http://127.0.0.1:8088/alerts")
    p.add_argument("--out-dir", default="~/.cache/crimsongate/soak")
    p.add_argument("--repo-dir", default=str(Path(__file__).resolve().parents[3]))
    args = p.parse_args()

    runner = SoakRunner(args)

    def _sig_handler(_signum: int, _frame: Any) -> None:
        runner.stop_event.set()

    signal.signal(signal.SIGTERM, _sig_handler)
    signal.signal(signal.SIGINT, _sig_handler)
    return runner.run()


if __name__ == "__main__":
    sys.exit(main())
