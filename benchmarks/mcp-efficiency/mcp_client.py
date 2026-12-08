"""Minimal MCP stdio client for the mcp-efficiency benchmark.

Speaks newline-delimited JSON-RPC 2.0 directly — no SDK dependency. Counts
protocol bytes per direction so the benchmark can report sizes without
depending on any specific client library.
"""

from __future__ import annotations

import json
import os
import subprocess
import time
from dataclasses import dataclass, field

PROTOCOL_VERSION = "2024-11-05"


@dataclass
class CallRecord:
    tool: str
    wall_ms: float
    request_bytes: int
    response_bytes: int
    is_error: bool
    result: object = None


@dataclass
class SessionStats:
    calls: list[CallRecord] = field(default_factory=list)
    init_ms: float = 0.0
    init_request_bytes: int = 0
    init_response_bytes: int = 0
    server_stderr_tail: str = ""
    # Raw JSON-RPC lines, populated only when capture_text=True (for tokenizer mode).
    request_texts: list[str] = field(default_factory=list)
    response_texts: list[str] = field(default_factory=list)


class MCPError(RuntimeError):
    pass


class MCPClient:
    def __init__(self, binary: str, env_extra: dict | None = None, cwd: str | None = None,
                 capture_text: bool = False):
        env = os.environ.copy()
        if env_extra:
            env.update(env_extra)
        self.proc = subprocess.Popen(
            [binary],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=env,
            cwd=cwd,
        )
        self._next_id = 1
        self._capture_text = capture_text
        self.stats = SessionStats()

    def _send(self, msg: dict) -> int:
        line = (json.dumps(msg, separators=(",", ":")) + "\n").encode("utf-8")
        if self._capture_text:
            self.stats.request_texts.append(line.decode("utf-8"))
        assert self.proc.stdin is not None
        self.proc.stdin.write(line)
        self.proc.stdin.flush()
        return len(line)

    def _read_message(self) -> dict:
        assert self.proc.stdout is not None
        raw = self.proc.stdout.readline()
        if not raw:
            raise MCPError("server closed stdout (process exited?)")
        if self._capture_text:
            self.stats.response_texts.append(raw.decode("utf-8", "replace"))
        self._last_response_bytes = getattr(self, "_last_response_bytes", 0) + len(raw)
        try:
            return json.loads(raw)
        except json.JSONDecodeError as exc:
            raise MCPError(f"non-JSON line on stdout: {raw[:200]!r}") from exc

    def request(self, method: str, params: dict | None = None) -> tuple[dict, int, int]:
        """Send a request, return (result-or-error payload, req_bytes, resp_bytes)."""
        mid = self._next_id
        self._next_id += 1
        msg = {"jsonrpc": "2.0", "id": mid, "method": method}
        if params is not None:
            msg["params"] = params
        req_bytes = self._send(msg)
        self._last_response_bytes = 0
        while True:
            resp = self._read_message()
            if resp.get("id") != mid:
                continue  # notification or response for a different id
            resp_bytes = self._last_response_bytes
            if "error" in resp:
                return {"_rpc_error": resp["error"]}, req_bytes, resp_bytes
            return resp.get("result", {}), req_bytes, resp_bytes

    def notify(self, method: str, params: dict | None = None) -> None:
        msg = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            msg["params"] = params
        self._send(msg)

    def initialize(self) -> None:
        t0 = time.perf_counter()
        result, req_b, resp_b = self.request(
            "initialize",
            {
                "protocolVersion": PROTOCOL_VERSION,
                "capabilities": {},
                "clientInfo": {"name": "mcp-efficiency-bench", "version": "0.1.0"},
            },
        )
        self.stats.init_ms = (time.perf_counter() - t0) * 1000.0
        self.stats.init_request_bytes = req_b
        self.stats.init_response_bytes = resp_b
        if "_rpc_error" in result:
            raise MCPError(f"initialize failed: {result['_rpc_error']}")
        self.notify("notifications/initialized")

    def call_tool(self, name: str, arguments: dict) -> CallRecord:
        t0 = time.perf_counter()
        result, req_b, resp_b = self.request(
            "tools/call", {"name": name, "arguments": arguments}
        )
        wall_ms = (time.perf_counter() - t0) * 1000.0
        is_error = False
        payload = result
        if isinstance(result, dict):
            is_error = bool(result.get("isError"))
            content = result.get("content")
            if isinstance(content, list) and content:
                text = content[0].get("text") if isinstance(content[0], dict) else None
                if isinstance(text, str):
                    try:
                        payload = json.loads(text)
                    except json.JSONDecodeError:
                        payload = text
        rec = CallRecord(
            tool=name,
            wall_ms=wall_ms,
            request_bytes=req_b,
            response_bytes=resp_b,
            is_error=is_error or "_rpc_error" in result if isinstance(result, dict) else is_error,
            result=payload,
        )
        self.stats.calls.append(rec)
        return rec

    def close(self) -> None:
        try:
            if self.proc.stdin:
                self.proc.stdin.close()
        except OSError:
            pass
        try:
            self.proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait(timeout=10)
        try:
            err = self.proc.stderr.read() if self.proc.stderr else b""
            self.stats.server_stderr_tail = err.decode("utf-8", "replace")[-4000:]
        except Exception:
            pass
