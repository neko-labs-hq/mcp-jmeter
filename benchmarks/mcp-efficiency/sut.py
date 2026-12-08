"""Tiny localhost SUT for the MCP efficiency benchmark.

Counts requests so scenarios can prove traffic actually flowed. No state
between runs beyond in-memory counters.
"""

from __future__ import annotations

import json
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class _State:
    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.count = 0
        self.active = 0
        self.peak = 0
        self.by_path: dict[str, int] = {}


STATE = _State()


class _Handler(BaseHTTPRequestHandler):
    def _handle(self) -> None:
        with STATE.lock:
            STATE.count += 1
            STATE.active += 1
            STATE.peak = max(STATE.peak, STATE.active)
            STATE.by_path[self.path.split("?")[0]] = STATE.by_path.get(self.path.split("?")[0], 0) + 1
        try:
            if self.path.startswith("/delay"):
                ms = 0
                for part in self.path.split("?", 1)[-1].split("&"):
                    if part.startswith("ms="):
                        ms = int(part[3:])
                if ms:
                    time.sleep(ms / 1000.0)
            body = json.dumps({"ok": True}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        finally:
            with STATE.lock:
                STATE.active -= 1

    do_GET = _handle
    do_POST = _handle

    def log_message(self, *args) -> None:  # silent — keep benchmark stdout clean
        pass


def start(host: str = "127.0.0.1", port: int = 0) -> tuple[ThreadingHTTPServer, str, int]:
    srv = ThreadingHTTPServer((host, port), _Handler)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    bound_host, bound_port = srv.server_address[:2]
    return srv, str(bound_host), int(bound_port)


def stats() -> dict:
    with STATE.lock:
        return {
            "requests": STATE.count,
            "peak_concurrency": STATE.peak,
            "by_path": dict(STATE.by_path),
        }
