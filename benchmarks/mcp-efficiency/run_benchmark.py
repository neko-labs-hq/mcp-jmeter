#!/usr/bin/env python3
"""MCP efficiency benchmark — measures the mcp-jmeter protocol surface without any
model or provider dependency.

Each scenario is a tool-call workflow executed over real stdio MCP (Go binary).
Per-run metrics: tool call count, bidirectional protocol bytes, estimated tokens
(bytes/4 heuristic — NOT a real tokenizer), wall time, and artifacts written
under JMETER_MCP_WORKDIR.

Runs multiple interleaved rounds (rotating scenario order each round) and
reports median/p95 rather than a single sample.

Usage:
    python run_benchmark.py [--rounds 5] [--bin <path-to-mcp-jmeter>]
                            [--repo <repo-root>] [--out results/run.json]
                            [--scenario name ...]

Requirements: Go toolchain (to build the binary if --bin is omitted), JMeter
(JMETER_HOME/JMETER_BIN/PATH) for requires_jmeter scenarios, Python 3.10+.
"""

from __future__ import annotations

import argparse
import glob
import json
import os
import shutil
import statistics
import subprocess
import sys
import tempfile
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import mcp_client  # noqa: E402
import sut  # noqa: E402

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parent.parent
SCENARIO_DIR = HERE / "scenarios"


def find_jmeter() -> str | None:
    for var in ("JMETER_BIN", "JMETER_HOME"):
        v = os.environ.get(var)
        if v:
            return v
    return shutil.which("jmeter") or shutil.which("jmeter.bat")


def build_binary(repo: Path, out_dir: Path) -> Path:
    exe = "mcp-jmeter.exe" if os.name == "nt" else "mcp-jmeter"
    target = out_dir / exe
    subprocess.run(
        ["go", "build", "-buildvcs=false", "-o", str(target), "./cmd/mcp-jmeter"],
        cwd=repo,
        check=True,
    )
    return target


def resolve_template(value, ctx: dict):
    if isinstance(value, str):
        for key, repl in ctx.items():
            value = value.replace("{{" + key + "}}", str(repl))
        return value
    if isinstance(value, dict):
        return {k: resolve_template(v, ctx) for k, v in value.items()}
    if isinstance(value, list):
        return [resolve_template(v, ctx) for v in value]
    return value


def first_glob(workdir: Path, pattern: str) -> str:
    hits = sorted(workdir.rglob(pattern))
    if not hits:
        raise RuntimeError(f"no {pattern} found under {workdir}")
    return str(hits[0])


def count_artifacts(workdir: Path) -> int:
    return sum(1 for p in workdir.rglob("*") if p.is_file())


def count_tokens(client: "mcp_client.MCPClient", encoding) -> int:
    """Count tokens across all captured JSON-RPC lines (both directions)."""
    total = 0
    for text in client.stats.request_texts + client.stats.response_texts:
        total += len(encoding.encode(text))
    return total


def run_scenario(binary: str, scenario: dict, sut_host: str, sut_port: int,
                 jmeter_ok: bool, encoding=None) -> dict:
    """Run one scenario with a fresh server and workdir -> full metrics."""
    workdir = Path(tempfile.mkdtemp(prefix="mcp-eff-work-"))
    client = mcp_client.MCPClient(
        binary, env_extra={"JMETER_MCP_WORKDIR": str(workdir)},
        capture_text=encoding is not None,
    )
    t_all = time.perf_counter()
    try:
        client.initialize()
        ctx = {
            "host": sut_host,
            "port": sut_port,
            "workdir": str(workdir),
        }
        calls = []
        tool_failed = 0
        for spec in scenario["calls"]:
            args = resolve_template(spec.get("args", {}), ctx)
            rec = client.call_tool(spec["tool"], args)
            ok_flag = True
            if isinstance(rec.result, dict):
                ok_flag = rec.result.get("ok", True)
            failed = rec.is_error or ok_flag is False
            if failed:
                tool_failed += 1
            calls.append({
                "tool": rec.tool,
                "wall_ms": round(rec.wall_ms, 2),
                "request_bytes": rec.request_bytes,
                "response_bytes": rec.response_bytes,
                "is_error": rec.is_error,
                "tool_ok": ok_flag,
            })
            # Refresh artifact templates after each call.
            try:
                ctx["jmx"] = first_glob(workdir, "*.jmx")
            except RuntimeError:
                pass
            try:
                ctx["jtl"] = first_glob(workdir, "*.jtl")
            except RuntimeError:
                pass
        wall_ms = (time.perf_counter() - t_all) * 1000.0
        req_bytes = client.stats.init_request_bytes + sum(c.request_bytes for c in client.stats.calls)
        resp_bytes = client.stats.init_response_bytes + sum(c.response_bytes for c in client.stats.calls)
        total_bytes = req_bytes + resp_bytes
        result = {
            "ok": True,
            "wall_ms": round(wall_ms, 2),
            "init_ms": round(client.stats.init_ms, 2),
            "tool_calls": len(calls),
            "tool_failed": tool_failed,
            "request_bytes": req_bytes,
            "response_bytes": resp_bytes,
            "protocol_bytes": total_bytes,
            "est_tokens": total_bytes // 4,  # bytes/4 heuristic — not a real tokenizer
            "artifacts": count_artifacts(workdir),
            "calls": calls,
            "sut_requests": None,  # populated by caller
        }
        if encoding is not None:
            result["tokens"] = count_tokens(client, encoding)
        return result
    except Exception as exc:  # noqa: BLE001 — record failure in benchmark output instead of crashing
        return {"ok": False, "error": f"{type(exc).__name__}: {exc}"}
    finally:
        client.close()
        shutil.rmtree(workdir, ignore_errors=True)


def percentile_nearest_rank(values: list[float], pct: float) -> float:
    if not values:
        return 0.0
    ordered = sorted(values)
    rank = max(1, int(-(-len(ordered) * pct // 100)))  # ceil(n*pct/100)
    return ordered[min(rank, len(ordered)) - 1]


def aggregate_metric(runs: list[dict], key: str) -> dict:
    vals = [r[key] for r in runs if r.get("ok") and key in r]
    if not vals:
        return {"median": None, "p95": None, "min": None, "max": None}
    return {
        "median": round(statistics.median(vals), 2),
        "p95": round(percentile_nearest_rank(vals, 95), 2),
        "min": round(min(vals), 2),
        "max": round(max(vals), 2),
    }


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--rounds", type=int, default=5, help="interleaved rounds (default 5)")
    ap.add_argument("--bin", help="path to mcp-jmeter binary; defaults to building from --repo")
    ap.add_argument("--repo", default=str(REPO_ROOT), help="repo root containing cmd/mcp-jmeter")
    ap.add_argument("--out", default=str(HERE / "results" / "run.json"))
    ap.add_argument("--scenario", action="append", help="run only this scenario name (repeatable)")
    ap.add_argument("--tokenizer", metavar="ENCODING",
                    help="count real tokens via tiktoken encoding (e.g. cl100k_base, "
                         "o200k_base); requires `pip install tiktoken`. Omit for "
                         "heuristic est_tokens only.")
    args = ap.parse_args()

    encoding = None
    if args.tokenizer:
        try:
            import tiktoken
        except ImportError:
            print("--tokenizer requires tiktoken: pip install tiktoken", file=sys.stderr)
            return 2
        try:
            encoding = tiktoken.get_encoding(args.tokenizer)
        except KeyError:
            print(f"invalid tokenizer: {args.tokenizer}", file=sys.stderr)
            return 2

    repo = Path(args.repo).resolve()
    binary = args.bin
    tmp = tempfile.mkdtemp(prefix="mcp-eff-bin-")
    try:
        if not binary:
            binary = str(build_binary(repo, Path(tmp)))
        if not Path(binary).exists():
            print(f"binary not found: {binary}", file=sys.stderr)
            return 2

        jmeter_ok = find_jmeter() is not None
        srv, sut_host, sut_port = sut.start()
        try:
            scenario_files = sorted(SCENARIO_DIR.glob("*.json"))
            scenarios = []
            for sf in scenario_files:
                sc = json.loads(sf.read_text(encoding="utf-8"))
                sc["_file"] = sf.name
                scenarios.append(sc)
            if args.scenario:
                wanted = set(args.scenario)
                scenarios = [s for s in scenarios if s["name"] in wanted]
                missing = wanted - {s["name"] for s in scenarios}
                if missing:
                    print(f"unknown scenario(s): {sorted(missing)}", file=sys.stderr)
                    return 2

            results: dict[str, dict] = {}
            for rnd in range(args.rounds):
                # Interleave: rotate scenario order each round.
                order = scenarios[rnd % len(scenarios):] + scenarios[: rnd % len(scenarios)]
                for sc in order:
                    name = sc["name"]
                    entry = results.setdefault(name, {
                        "description": sc.get("description", ""),
                        "requires_jmeter": sc.get("requires_jmeter", False),
                        "requires_sut": sc.get("requires_sut", False),
                        "expect_all_error": sc.get("expect_all_error", False),
                        "runs": [],
                    })
                    if sc.get("requires_jmeter") and not jmeter_ok:
                        entry["runs"].append({"ok": False, "skipped": "no jmeter"})
                        continue
                    before = sut.stats()["requests"]
                    run = run_scenario(binary, sc, sut_host, sut_port, jmeter_ok, encoding)
                    if run.get("ok"):
                        run["sut_requests_delta"] = sut.stats()["requests"] - before
                    entry["runs"].append(run)
                    status = "ok" if run.get("ok") else f"FAIL {run.get('error')}"
                    print(f"[round {rnd + 1}] {name}: {status} "
                          f"({run.get('tool_calls', '?')} calls, "
                          f"{run.get('protocol_bytes', '?')}B, "
                          f"{run.get('wall_ms', '?')}ms)")

            out = {
                "benchmark": "mcp-efficiency",
                "generated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
                "binary": binary,
                "rounds_requested": args.rounds,
                "jmeter_detected": jmeter_ok,
                "sut": {"host": sut_host, "port": sut_port},
                "tokenizer": args.tokenizer,
                "metrics_note": (
                    "est_tokens = protocol_bytes/4 — heuristic, NOT a provider "
                    "tokenizer. Actual tokens depend on client/model."
                    + (f" 'tokens' counted with tiktoken {args.tokenizer} on "
                       "JSON-RPC wire text — still not provider usage."
                       if args.tokenizer else "")
                ),
                "scenarios": {},
            }
            for name, entry in results.items():
                good = [r for r in entry["runs"] if r.get("ok") and not r.get("skipped")]
                metric_keys = ["tool_calls", "tool_failed", "protocol_bytes", "est_tokens",
                               "wall_ms", "artifacts", "init_ms", "sut_requests_delta"]
                if encoding is not None:
                    metric_keys.append("tokens")
                agg = {k: aggregate_metric(good, k) for k in metric_keys}
                entry_out = {k: v for k, v in entry.items() if k != "runs"}
                entry_out["successful_runs"] = len(good)
                entry_out["runs"] = entry["runs"]
                entry_out["aggregate"] = agg
                out["scenarios"][name] = entry_out

            out_path = Path(args.out)
            out_path.parent.mkdir(parents=True, exist_ok=True)
            out_path.write_text(json.dumps(out, indent=2, ensure_ascii=False), encoding="utf-8")
            print(f"\nwrote {out_path}")
            return 0
        finally:
            srv.shutdown()
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
