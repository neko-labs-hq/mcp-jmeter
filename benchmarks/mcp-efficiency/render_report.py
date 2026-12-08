#!/usr/bin/env python3
"""Render benchmark results as an SVG bar chart (stdlib only, no dependencies).

    python render_report.py --results results/example.json \
        --svg ../../docs/assets/mcp-efficiency.svg

Plots median protocol_bytes per scenario — the primary benchmark metric.
"""

from __future__ import annotations

import argparse
import html
import json
import sys
from pathlib import Path

WIDTH = 680
ROW_H = 34
TOP = 64
BAR_H = 20
LEFT = 170          # space for scenario name
RIGHT = 90          # space for value label
MAX_BAR_W = WIDTH - LEFT - RIGHT


def fmt_bytes(n: float) -> str:
    if n >= 1024:
        return f"{n / 1024:.1f} KB"
    return f"{int(n)} B"


def load_scenarios(path: Path) -> list[tuple[str, float]]:
    data = json.loads(path.read_text(encoding="utf-8"))
    rows = []
    for name, sc in data.get("scenarios", {}).items():
        med = sc.get("aggregate", {}).get("protocol_bytes", {}).get("median")
        if med is not None:
            rows.append((name, float(med)))
    rows.sort(key=lambda r: -r[1])
    return rows


def render(rows: list[tuple[str, float]], source: str) -> str:
    height = TOP + ROW_H * len(rows) + 40
    max_v = max(v for _, v in rows) or 1
    parts = [
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{WIDTH}" height="{height}" '
        f'font-family="ui-monospace, SFMono-Regular, Menlo, Consolas, monospace">',
        f'<rect width="{WIDTH}" height="{height}" fill="#ffffff"/>',
        f'<text x="{LEFT}" y="30" font-size="15" font-weight="600" fill="#1f2328">'
        f'MCP protocol bytes per workflow (median)</text>',
        f'<text x="{LEFT}" y="48" font-size="11" fill="#656d76">'
        f'{html.escape(source)} — JSON-RPC request+response, incl. initialize</text>',
    ]
    for i, (name, value) in enumerate(rows):
        y = TOP + i * ROW_H
        bar_w = max(2, int(MAX_BAR_W * value / max_v))
        parts.append(
            f'<text x="{LEFT - 10}" y="{y + BAR_H - 6}" font-size="12" '
            f'fill="#1f2328" text-anchor="end">{html.escape(name)}</text>'
        )
        parts.append(
            f'<rect x="{LEFT}" y="{y}" width="{bar_w}" height="{BAR_H}" rx="3" '
            f'fill="#0969da"/>'
        )
        parts.append(
            f'<text x="{LEFT + bar_w + 8}" y="{y + BAR_H - 6}" font-size="12" '
            f'fill="#1f2328">{fmt_bytes(value)}</text>'
        )
    parts.append(
        f'<text x="{LEFT}" y="{height - 12}" font-size="10" fill="#656d76">'
        f'est_tokens ≈ bytes/4 (heuristic) — not provider token usage</text>'
    )
    parts.append("</svg>")
    return "\n".join(parts) + "\n"


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--results", required=True, help="results file from run_benchmark.py")
    ap.add_argument("--svg", required=True, help="output SVG path")
    args = ap.parse_args()

    rows = load_scenarios(Path(args.results))
    if not rows:
        print("no scenarios with aggregate.protocol_bytes.median", file=sys.stderr)
        return 1
    svg = render(rows, Path(args.results).name)
    out = Path(args.svg)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(svg, encoding="utf-8")
    print(f"wrote {out} ({len(rows)} scenarios)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
