#!/usr/bin/env python3
"""Trend analyzer & v1.0.0 pass/fail evaluator for CrimsonGate soak runs."""

import argparse
import json
import sys
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple


REQUIRED_FAULTS = [
    "kill_session",
    "restart_oracle",
    "idle_window",
    "large_lob",
    "cancel_timeout",
]


def read_jsonl(path: Path) -> List[Dict[str, Any]]:
    if not path.exists():
        return []
    rows: List[Dict[str, Any]] = []
    for line in path.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            rows.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    return rows


def linear_slope_per_hour(points: List[Tuple[float, float]]) -> Optional[float]:
    """Return OLS slope (dy per 3600s) for (elapsed_sec, y) points."""
    n = len(points)
    if n < 2:
        return None
    xs = [p[0] / 3600.0 for p in points]
    ys = [p[1] for p in points]
    mx = sum(xs) / n
    my = sum(ys) / n
    denom = sum((x - mx) ** 2 for x in xs)
    if denom <= 1e-12:
        return 0.0
    num = sum((x - mx) * (y - my) for x, y in zip(xs, ys))
    return num / denom


def analyze(run_dir: Path, min_hours: float, warmup_sec: int, max_rss_slope_mb_hr: float) -> Dict[str, Any]:
    meta_path = run_dir / "run_meta.json"
    meta = json.loads(meta_path.read_text(encoding="utf-8")) if meta_path.exists() else {}
    samples = read_jsonl(run_dir / "samples.jsonl")
    minutes = read_jsonl(run_dir / "load_minutes.jsonl")
    hours = read_jsonl(run_dir / "load_hours.jsonl")
    faults = read_jsonl(run_dir / "faults.jsonl")

    elapsed_sec = 0
    if samples:
        elapsed_sec = max(elapsed_sec, max(int(s.get("elapsed_sec", 0)) for s in samples))
    if minutes:
        elapsed_sec = max(elapsed_sec, max(int(m.get("elapsed_sec", 0)) for m in minutes))
    elapsed_hours = round(elapsed_sec / 3600.0, 3)

    # RSS slope after warmup
    valid_rss = [
        (float(s["elapsed_sec"]), float(s["plugin_rss_kb"]) / 1024.0)
        for s in samples
        if int(s.get("plugin_rss_kb", -1)) > 0
    ]
    post_warmup_rss = [p for p in valid_rss if p[0] >= warmup_sec]
    rss_slope_mb_hr = linear_slope_per_hour(post_warmup_rss if len(post_warmup_rss) >= 2 else valid_rss)
    rss_start_mb = round(valid_rss[0][1], 2) if valid_rss else None
    rss_end_mb = round(valid_rss[-1][1], 2) if valid_rss else None
    rss_max_mb = round(max(p[1] for p in valid_rss), 2) if valid_rss else None

    # Plugin PID stability & panics
    pids_seen = sorted({
        str(s.get("plugin_pids", ""))
        for s in samples
        if s.get("plugin_pids") not in (None, "", "none")
    })
    panics_total = sum(max(0, int(s.get("plugin_panics", 0))) for s in samples)
    plugin_procs_zero = sum(1 for s in samples if int(s.get("plugin_procs", 0)) <= 0)

    # Goroutines baseline vs final
    goroutines = [int(s["grafana_goroutines"]) for s in samples if int(s.get("grafana_goroutines", -1)) > 0]
    g_base = goroutines[0] if goroutines else None
    g_end = goroutines[-1] if goroutines else None
    g_max = max(goroutines) if goroutines else None
    g_ok = True
    if g_base is not None and g_end is not None:
        g_ok = g_end <= max(g_base * 1.35 + 25, g_base + 40)

    # Heap inuse
    heaps_mb = [
        round(int(s["grafana_heap_inuse_bytes"]) / (1024 * 1024), 2)
        for s in samples
        if int(s.get("grafana_heap_inuse_bytes", -1)) > 0
    ]

    # Load stats
    total_reqs = sum(int(m.get("count", 0)) for m in minutes)
    total_ok = sum(int(m.get("ok", 0)) for m in minutes)
    total_clean_err = sum(int(m.get("clean_errors", 0)) for m in minutes)
    total_fault_err = sum(int(m.get("fault_window_errors", 0)) for m in minutes)
    clean_err_pct = round((100.0 * total_clean_err / total_reqs), 4) if total_reqs else 0.0

    # Latency stability: compare first vs last hour (or first vs last third of minutes if <2 hours)
    p95_first: Optional[float] = None
    p95_last: Optional[float] = None
    if len(hours) >= 2:
        p95_first = float(hours[0].get("p95_ms", 0.0))
        p95_last = float(hours[-1].get("p95_ms", 0.0))
    elif len(minutes) >= 3:
        non_empty = [float(m["p95_ms"]) for m in minutes if int(m.get("ok", 0)) > 0]
        if len(non_empty) >= 2:
            p95_first = non_empty[0]
            p95_last = non_empty[-1]
    p95_ratio = round(p95_last / p95_first, 3) if (p95_first and p95_first > 0 and p95_last is not None) else None

    # Faults coverage & recovery
    fault_counts: Dict[str, int] = {f: 0 for f in REQUIRED_FAULTS}
    fault_failures: List[Dict[str, Any]] = []
    max_recovery_sec = 0.0
    for flt in faults:
        if flt.get("status") == "stopped_at_run_end":
            continue
        ft = flt.get("fault_type", "")
        if ft in fault_counts:
            fault_counts[ft] += 1
        rec_s = float(flt.get("recovery_sec", 0.0))
        max_recovery_sec = max(max_recovery_sec, rec_s)
        if flt.get("status") != "ok" or rec_s > 60.0:
            fault_failures.append(flt)

    missing_faults = [f for f, c in fault_counts.items() if c == 0]

    # Webhook alerts
    webhook_vals = [int(s.get("webhook_events", -1)) for s in samples if int(s.get("webhook_events", -1)) >= 0]
    webhook_max = max(webhook_vals) if webhook_vals else -1

    checks = {
        "duration_ok": elapsed_hours >= min_hours,
        "rss_slope_ok": (rss_slope_mb_hr is not None) and (rss_slope_mb_hr < max_rss_slope_mb_hr),
        "pid_stable_ok": len(pids_seen) <= 1 and plugin_procs_zero == 0,
        "zero_panics_ok": panics_total == 0,
        "goroutines_ok": g_ok,
        "p95_stable_ok": (p95_ratio is None) or (p95_ratio <= 1.5),
        "clean_errors_ok": total_clean_err == 0,
        "fault_coverage_ok": len(missing_faults) == 0,
        "fault_recovery_ok": len(fault_failures) == 0 and max_recovery_sec <= 60.0,
        "alerts_ok": webhook_max > 0,
    }
    passed = all(checks.values())

    return {
        "run_id": meta.get("run_id", run_dir.name),
        "git_sha": meta.get("git_sha", "unknown"),
        "verdict": "PASS" if passed else "FAIL",
        "elapsed_hours": elapsed_hours,
        "min_hours_required": min_hours,
        "samples_count": len(samples),
        "total_requests": total_reqs,
        "total_ok": total_ok,
        "clean_errors": total_clean_err,
        "clean_error_pct": clean_err_pct,
        "fault_window_errors": total_fault_err,
        "rss_mb": {
            "start": rss_start_mb,
            "end": rss_end_mb,
            "max": rss_max_mb,
            "slope_mb_per_hr": round(rss_slope_mb_hr, 4) if rss_slope_mb_hr is not None else None,
        },
        "plugin_pids_seen": pids_seen,
        "plugin_procs_zero_samples": plugin_procs_zero,
        "plugin_panics": panics_total,
        "goroutines": {"baseline": g_base, "end": g_end, "max": g_max},
        "grafana_heap_mb": {
            "start": heaps_mb[0] if heaps_mb else None,
            "end": heaps_mb[-1] if heaps_mb else None,
            "max": max(heaps_mb) if heaps_mb else None,
        },
        "latency_p95_ms": {"first": p95_first, "last": p95_last, "ratio": p95_ratio},
        "faults": {
            "counts": fault_counts,
            "missing": missing_faults,
            "max_recovery_sec": round(max_recovery_sec, 2),
            "failures": fault_failures,
        },
        "webhook_events_max": webhook_max,
        "hourly_load": hours,
        "checks": checks,
    }


def format_markdown(res: Dict[str, Any]) -> str:
    lines = [
        f"### Soak Verdict: **{res['verdict']}** (`{res['run_id']}`, commit `{res['git_sha']}`)",
        f"- Duration: **{res['elapsed_hours']}h** (req >= {res['min_hours_required']}h) | Samples: {res['samples_count']} | Total queries: {res['total_requests']:,} (ok={res['total_ok']:,}, clean_err={res['clean_errors']}, fault_win_err={res['fault_window_errors']})",
        f"- Plugin RSS: start={res['rss_mb']['start']} MB, end={res['rss_mb']['end']} MB, max={res['rss_mb']['max']} MB, slope=**{res['rss_mb']['slope_mb_per_hr']} MB/h** (< 1.0 MB/h)",
        f"- Stability: PIDs={res['plugin_pids_seen']} (zero-proc samples={res['plugin_procs_zero_samples']}), panics={res['plugin_panics']}, goroutines={res['goroutines']}",
        f"- Latency p95: first={res['latency_p95_ms']['first']} ms, last={res['latency_p95_ms']['last']} ms, ratio={res['latency_p95_ms']['ratio']} (<= 1.5x)",
        f"- Faults: {res['faults']['counts']} | missing={res['faults']['missing']} | max_recovery={res['faults']['max_recovery_sec']}s (<= 60s) | failures={len(res['faults']['failures'])}",
        f"- Alert webhook events: {res['webhook_events_max']}",
        f"- Checks: " + ", ".join(f"{k}={'PASS' if v else 'FAIL'}" for k, v in res["checks"].items()),
    ]
    if res["hourly_load"]:
        lines.append("")
        lines.append("| Hour | Queries | OK | Clean Err | Fault Err | p50 ms | p95 ms | p99 ms |")
        lines.append("|---:|---:|---:|---:|---:|---:|---:|---:|")
        for h in res["hourly_load"]:
            lines.append(
                f"| {h.get('hour_index')} | {h.get('count')} | {h.get('ok')} | "
                f"{h.get('clean_errors')} | {h.get('fault_window_errors')} | "
                f"{h.get('p50_ms')} | {h.get('p95_ms')} | {h.get('p99_ms')} |"
            )
    return "\n".join(lines)


def main() -> int:
    p = argparse.ArgumentParser(description="Analyze CrimsonGate soak run")
    p.add_argument("run_dir", help="Path to ~/.cache/crimsongate/soak/<run-id>")
    p.add_argument("--min-hours", type=float, default=4.0)
    p.add_argument("--warmup-sec", type=int, default=1800)
    p.add_argument("--max-rss-slope", type=float, default=1.0)
    p.add_argument("--json", action="store_true")
    args = p.parse_args()

    res = analyze(Path(args.run_dir).expanduser().resolve(), args.min_hours, args.warmup_sec, args.max_rss_slope)
    if args.json:
        print(json.dumps(res, indent=2))
    else:
        print(format_markdown(res))
    return 0 if res["verdict"] == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
