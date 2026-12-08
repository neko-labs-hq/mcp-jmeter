#!/usr/bin/env python3
"""Sanity-check a run_benchmark.py output file.

    python verify.py results/run.json

Checks structure, metric consistency, and key invariants: error_path must
fail every tool call, requires_jmeter scenarios cannot pass when JMeter is
missing, and est_tokens must equal protocol_bytes // 4.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

REQUIRED_RUN_KEYS = {"ok", "wall_ms", "tool_calls", "protocol_bytes", "est_tokens"}
AGG_KEYS = ("tool_calls", "protocol_bytes", "est_tokens", "wall_ms", "artifacts")


def fail(msg: str) -> None:
    print(f"VERIFY FAIL: {msg}")
    sys.exit(1)


def main() -> int:
    if len(sys.argv) != 2:
        print(__doc__)
        return 2
    path = Path(sys.argv[1])
    if not path.exists():
        fail(f"file not found: {path}")
    data = json.loads(path.read_text(encoding="utf-8"))

    if data.get("benchmark") != "mcp-efficiency":
        fail("benchmark != mcp-efficiency")
    scenarios = data.get("scenarios")
    if not isinstance(scenarios, dict) or not scenarios:
        fail("scenarios empty or invalid type")

    for name, sc in scenarios.items():
        runs = sc.get("runs")
        if not isinstance(runs, list) or not runs:
            fail(f"{name}: empty runs")
        if "aggregate" not in sc:
            fail(f"{name}: missing aggregate")
        for k in AGG_KEYS:
            if k not in sc["aggregate"]:
                fail(f"{name}: aggregate missing {k}")

        good = [r for r in runs if r.get("ok") and not r.get("skipped")]
        for r in good:
            missing = REQUIRED_RUN_KEYS - set(r)
            if missing:
                fail(f"{name}: run missing keys {missing}")
            if r["est_tokens"] != r["protocol_bytes"] // 4:
                fail(f"{name}: est_tokens != protocol_bytes // 4")
            if r["protocol_bytes"] <= 0:
                fail(f"{name}: protocol_bytes <= 0")
            if r["tool_calls"] < 1:
                fail(f"{name}: tool_calls < 1")

        if sc.get("expect_all_error") and good:
            for r in good:
                if r.get("tool_failed", 0) < r.get("tool_calls", 1):
                    fail(f"{name}: expect_all_error but at least one call succeeded")

        if sc.get("requires_jmeter") and not data.get("jmeter_detected"):
            if good:
                fail(f"{name}: requires_jmeter passed without JMeter detected")

        # Aggregate median must fall within [min, max] of good runs.
        vals = [r["wall_ms"] for r in good]
        if vals:
            med = sc["aggregate"]["wall_ms"]["median"]
            if not (min(vals) - 1e-6 <= med <= max(vals) + 1e-6):
                fail(f"{name}: median wall_ms outside [min,max]")

    print(f"VERIFY OK — {len(scenarios)} scenarios, "
          f"jmeter_detected={data.get('jmeter_detected')}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
