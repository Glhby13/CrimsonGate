#!/usr/bin/env python3
"""Minimal local webhook receiver for CrimsonGate Grafana alerting tests."""

from collections import deque
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os

MAX_PAYLOAD_BYTES = 1024 * 1024
MAX_EVENTS = 200
EVENTS = deque(maxlen=MAX_EVENTS)


class WebhookHandler(BaseHTTPRequestHandler):
    def _send_json(self, code: int, payload: object) -> None:
        body = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/healthz":
            self._send_json(200, {"status": "ok"})
            return
        if self.path in ("/requests", "/alerts"):
            self._send_json(200, {"count": len(EVENTS), "events": list(EVENTS)})
            return
        self._send_json(404, {"error": "not found"})

    def do_DELETE(self) -> None:  # noqa: N802
        if self.path in ("/requests", "/alerts"):
            EVENTS.clear()
            self._send_json(200, {"status": "cleared"})
            return
        self._send_json(404, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802
        length = int(self.headers.get("Content-Length", "0"))
        if length > MAX_PAYLOAD_BYTES:
            self._send_json(413, {"error": "payload too large"})
            return
        raw = self.rfile.read(length) if length > 0 else b""
        try:
            parsed = json.loads(raw.decode("utf-8")) if raw else None
        except ValueError:
            parsed = raw.decode("utf-8", errors="replace")
        EVENTS.append(
            {
                "receivedAt": datetime.now(timezone.utc).isoformat(),
                "path": self.path,
                "payload": parsed,
            }
        )
        self._send_json(200, {"status": "accepted", "count": len(EVENTS)})

    def log_message(self, fmt: str, *args: object) -> None:
        if os.environ.get("WEBHOOK_QUIET") != "1":
            super().log_message(fmt, *args)


if __name__ == "__main__":
    port = int(os.environ.get("PORT", "8080"))
    server = ThreadingHTTPServer(("0.0.0.0", port), WebhookHandler)
    print(f"CrimsonGate alert-webhook listening on 0.0.0.0:{port}", flush=True)
    server.serve_forever()
