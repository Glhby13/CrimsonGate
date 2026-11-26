#!/usr/bin/env python3
"""Resolve, download and verify Grafana catalog plugins for an offline image.

Author / Agent: Claude Code (claude-opus-5-5)

For each requested plugin (``id`` or ``id@version``) this picks the newest catalog
version whose ``grafanaDependency`` accepts the target Grafana version (or the
pinned version, which must also be compatible), downloads the package(s),
verifies the catalog SHA-256 and extracts them into::

    <out>/any/<id>/            arch-independent package ("any")
    <out>/linux-amd64/<id>/    per-arch packages for backend plugins
    <out>/linux-arm64/<id>/

and writes ``<out>/plugins.lock`` (TSV) describing exactly what was bundled.
Only the Python standard library is used. Network access: grafana.com only.
"""
from __future__ import annotations

import argparse
import hashlib
import io
import json
import re
import shutil
import sys
import time
import urllib.error
import urllib.request
import zipfile
from pathlib import Path

API = "https://grafana.com/api/plugins"
UA = "crimsongate-build/1.0 (+https://github.com/)"
ID_RE = re.compile(r"^[a-z0-9][a-z0-9-]*[a-z0-9]$")
VER_RE = re.compile(r"^[0-9][0-9A-Za-z.+-]*$")
ARCHES = ("linux-amd64", "linux-arm64")


# --------------------------------------------------------------------------- semver
def _parse(v: str) -> tuple[int, int, int, tuple]:
    """Parse a (possibly partial / x-ranged) version. Missing or x parts -> 0."""
    v = v.strip().lstrip("v=")
    core, _, pre = v.partition("-")
    core = core.split("+", 1)[0]
    parts = [p for p in core.split(".")]
    nums = []
    for p in (parts + ["0", "0", "0"])[:3]:
        nums.append(0 if p in ("x", "X", "*", "") else int(re.sub(r"\D.*", "", p) or 0))
    # A prerelease sorts before the release; "-0" is the lowest possible prerelease.
    pre_key: tuple = (1,) if not pre else (0, pre)
    return nums[0], nums[1], nums[2], pre_key


def _cmp(a: str, b: str) -> int:
    pa, pb = _parse(a), _parse(b)
    return (pa > pb) - (pa < pb)


def _xparts(v: str) -> int:
    """Number of concrete leading numeric parts in an x-range (1.x -> 1)."""
    n = 0
    for p in v.strip().lstrip("v=").split("-")[0].split("."):
        if p in ("x", "X", "*", ""):
            break
        n += 1
    return n


def _comparator(token: str, version: str) -> bool:
    m = re.match(r"^(>=|<=|>|<|=|\^|~)?\s*(.+)$", token)
    if not m:
        return False
    op, rng = m.group(1) or "", m.group(2)
    if rng in ("*", "x", "X"):
        return True
    major, minor, patch, _ = _parse(rng)
    if op == "^":
        lo = rng
        hi = f"{major + 1}.0.0-0" if major > 0 else (f"0.{minor + 1}.0-0" if minor > 0 else f"0.0.{patch + 1}-0")
        return _cmp(version, lo) >= 0 and _cmp(version, hi) < 0
    if op == "~":
        hi = f"{major}.{minor + 1}.0-0" if _xparts(rng) >= 2 else f"{major + 1}.0.0-0"
        return _cmp(version, rng) >= 0 and _cmp(version, hi) < 0
    if op == "" and _xparts(rng) < 3 and not re.search(r"-", rng):
        # "10.x" / "10" -> [10.0.0, 11.0.0)
        n = _xparts(rng)
        hi = f"{major + 1}.0.0-0" if n <= 1 else f"{major}.{minor + 1}.0-0"
        return _cmp(version, f"{major}.{minor}.0-0") >= 0 and _cmp(version, hi) < 0
    c = _cmp(version, rng)
    return {">=": c >= 0, "<=": c <= 0, ">": c > 0, "<": c < 0, "=": c == 0, "": c == 0}[op]


def satisfies(version: str, rng: str | None) -> bool:
    """npm-style range check (>=, <, ^, ~, x-ranges, hyphen ranges, ||)."""
    if not rng or not rng.strip():
        return True
    for alt in rng.split("||"):
        alt = alt.strip()
        hy = re.match(r"^(\S+)\s+-\s+(\S+)$", alt)
        if hy:
            if _cmp(version, hy.group(1)) >= 0 and _cmp(version, hy.group(2)) <= 0:
                return True
            continue
        tokens = re.findall(r"(?:>=|<=|>|<|=|\^|~)?\s*[0-9xX*][0-9A-Za-z.+*-]*", alt)
        if tokens and all(_comparator(t.replace(" ", ""), version) for t in tokens):
            return True
    return False


# --------------------------------------------------------------------------- http
def _get(url: str, *, binary: bool = False, attempts: int = 6):
    delay = 3.0
    for i in range(attempts):
        try:
            req = urllib.request.Request(url, headers={"User-Agent": UA, "Accept": "application/json, */*"})
            with urllib.request.urlopen(req, timeout=60) as r:
                data = r.read()
            return data if binary else json.loads(data)
        except urllib.error.HTTPError as e:
            if e.code == 404:
                raise
            err = e
        except (urllib.error.URLError, ConnectionError, TimeoutError) as e:  # grafana.com resets bursts
            err = e
        if i < attempts - 1:
            time.sleep(delay)
            delay = min(delay * 2, 30)
    raise RuntimeError(f"GET {url} failed after {attempts} attempts: {err}")


# --------------------------------------------------------------------------- main
def parse_specs(args: list[str], plugins_file: str | None) -> list[tuple[str, str | None]]:
    raw = list(args)
    if plugins_file:
        for line in Path(plugins_file).read_text(encoding="utf-8").splitlines():
            line = line.split("#", 1)[0].strip()
            if line:
                raw.extend(line.split())
    seen: dict[str, str | None] = {}
    for spec in raw:
        pid, _, ver = spec.partition("@")
        if not ID_RE.match(pid):
            sys.exit(f"ERROR: invalid plugin id: {spec!r}")
        if ver and not VER_RE.match(ver):
            sys.exit(f"ERROR: invalid plugin version: {spec!r}")
        if pid in seen and seen[pid] != (ver or None):
            sys.exit(f"ERROR: plugin {pid} requested twice with different versions")
        seen[pid] = ver or None
    return list(seen.items())


def pick_version(pid: str, pinned: str | None, grafana: str) -> dict:
    items = _get(f"{API}/{pid}/versions")["items"]
    if pinned:
        match = [v for v in items if v.get("version") == pinned]
        if not match:
            sys.exit(f"ERROR: {pid}@{pinned} not found in the catalog")
        v = match[0]
        if not satisfies(grafana, v.get("grafanaDependency")):
            sys.exit(f"ERROR: {pid}@{pinned} requires Grafana {v.get('grafanaDependency')}, not {grafana}")
    else:
        ok = [v for v in items
              if v.get("status", "active") == "active" and satisfies(grafana, v.get("grafanaDependency"))]
        if not ok:
            sys.exit(f"ERROR: no {pid} version is compatible with Grafana {grafana}")
        ok.sort(key=lambda v: _parse(v["version"]), reverse=True)
        v = ok[0]
    if v.get("angularDetected"):
        sys.exit(f"ERROR: {pid}@{v['version']} uses AngularJS, which Grafana 12+ cannot load")
    return v


def extract(zbytes: bytes, pid: str, dest: Path) -> None:
    with zipfile.ZipFile(io.BytesIO(zbytes)) as zf:
        names = zf.namelist()
        tops = {n.split("/", 1)[0] for n in names if n.strip("/")}
        if len(tops) != 1:
            sys.exit(f"ERROR: {pid}: unexpected archive layout {sorted(tops)[:5]}")
        top = tops.pop()
        target = dest / pid
        if target.exists():
            shutil.rmtree(target)
        for info in zf.infolist():
            rel = Path(info.filename).relative_to(top) if info.filename.rstrip("/") != top else Path()
            if rel.is_absolute() or ".." in rel.parts:
                sys.exit(f"ERROR: {pid}: unsafe path in archive: {info.filename}")
            out = target / rel
            if info.is_dir():
                out.mkdir(parents=True, exist_ok=True)
                continue
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_bytes(zf.read(info))
            mode = (info.external_attr >> 16) & 0o777
            out.chmod(0o755 if mode & 0o111 else 0o644)
    pj = target / "plugin.json"
    if not pj.is_file():
        found = list(target.rglob("plugin.json"))
        if not found:
            sys.exit(f"ERROR: {pid}: plugin.json missing in archive")
        pj = found[0]
    if json.loads(pj.read_text(encoding="utf-8")).get("id") != pid:
        sys.exit(f"ERROR: {pid}: plugin.json id does not match")


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--grafana-version", required=True)
    ap.add_argument("--out", required=True, help="output directory (wiped)")
    ap.add_argument("--cache", required=True, help="download cache directory")
    ap.add_argument("--plugins-file")
    ap.add_argument("--resolve-only", action="store_true", help="print the plan, do not download")
    ap.add_argument("plugins", nargs="*")
    a = ap.parse_args()

    specs = parse_specs(a.plugins, a.plugins_file)
    out, cache = Path(a.out), Path(a.cache)
    if not a.resolve_only:
        if out.exists():
            shutil.rmtree(out)
        for sub in ("any", *ARCHES):
            (out / sub).mkdir(parents=True, exist_ok=True)
        cache.mkdir(parents=True, exist_ok=True)

    lock = ["# id\tversion\tpackage\tsha256\tgrafanaDependency\tpinned"]
    for pid, pinned in specs:
        v = pick_version(pid, pinned, a.grafana_version)
        ver, pkgs = v["version"], v.get("packages") or {}
        if "any" in pkgs:
            wanted = {"any": pkgs["any"]}
        else:
            missing = [arch for arch in ARCHES if arch not in pkgs]
            if missing:
                sys.exit(f"ERROR: {pid}@{ver} has no package for {', '.join(missing)} (has: {', '.join(pkgs) or 'none'})")
            wanted = {arch: pkgs[arch] for arch in ARCHES}
        print(f"  {pid}@{ver}  [{', '.join(wanted)}]  grafana {v.get('grafanaDependency') or '*'}")
        for pkg, meta in wanted.items():
            sha = (meta.get("sha256") or "").lower()
            lock.append(f"{pid}\t{ver}\t{pkg}\t{sha}\t{v.get('grafanaDependency') or '*'}\t{'yes' if pinned else 'no'}")
            if a.resolve_only:
                continue
            if not re.fullmatch(r"[0-9a-f]{64}", sha):
                sys.exit(f"ERROR: {pid}@{ver} ({pkg}) has no catalog sha256; refusing unverified download")
            cached = cache / f"{pid}-{ver}-{pkg}.zip"
            data = cached.read_bytes() if cached.is_file() else b""
            if hashlib.sha256(data).hexdigest() != sha:
                url = "https://grafana.com" + meta["downloadUrl"] if meta.get("downloadUrl", "").startswith("/") \
                    else f"{API}/{pid}/versions/{ver}/download" + ("" if pkg == "any" else f"?os=linux&arch={pkg.split('-')[1]}")
                data = _get(url, binary=True)
                if hashlib.sha256(data).hexdigest() != sha:
                    sys.exit(f"ERROR: {pid}@{ver} ({pkg}) sha256 mismatch")
                cached.write_bytes(data)
                time.sleep(1.5)  # stay below the catalog's burst limit
            extract(data, pid, out / pkg)

    if not a.resolve_only:
        (out / "plugins.lock").write_text("\n".join(lock) + "\n", encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
