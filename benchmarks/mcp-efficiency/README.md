# mcp-efficiency — MCP server protocol-surface benchmark

A **provider-neutral** benchmark: it measures what the MCP server controls —
tool call count, protocol bytes, wall time, artifacts — not any specific
model or client. No transcripts, no real token usage, no credentials.

## What it measures

Each scenario is a `tools/call` workflow over **real stdio MCP** (the Go
binary built from this repo), with a fresh server + `JMETER_MCP_WORKDIR`
per run:

| Metric | Meaning |
|---|---|
| `tool_calls` | number of `tools/call` requests in the workflow |
| `protocol_bytes` | total JSON-RPC 2 bytes both directions (incl. `initialize`) |
| `est_tokens` | `protocol_bytes / 4` — a **heuristic**, not a real tokenizer |
| `wall_ms` | total session wall time (init + every call) |
| `artifacts` | files produced in the workdir (JMX/JTL/log/report) |
| `sut_requests_delta` | real requests reaching the SUT (proves traffic ran) |

`manual_pipeline` (create → validate → run → analyze → SLO, 5 calls) compares
directly against `suite_pipeline` (create → `run_test_suite`, 2 calls) —
that is the point of the benchmark: same result, different round-trips.

## How to run

```powershell
# Build the binary, then run 5 interleaved rounds (scenario order rotates):
python run_benchmark.py --rounds 5

# With a prebuilt binary:
python run_benchmark.py --bin <path-to-mcp-jmeter>/bin/mcp-jmeter

# Scenarios that need no JMeter only:
python run_benchmark.py --scenario plan_only --scenario error_path

# Token counting with a specific tokenizer (needs `pip install tiktoken`):
python run_benchmark.py --rounds 5 --tokenizer cl100k_base

# Verify a results file:
python verify.py results/run.json

# Render an SVG chart from a results file:
python render_report.py --results results/example.json \
    --svg ../../docs/assets/mcp-efficiency.svg
```

Requirements: Python 3.10+, a Go toolchain (unless `--bin` is passed), JMeter
for `requires_jmeter` scenarios (detected via `JMETER_BIN`/`JMETER_HOME`/PATH
— missing → scenario `skipped`, not failed). The SUT is a small loopback HTTP
server (`sut.py`) started automatically; no configuration needed.
`--tokenizer` is optional: accepts any tiktoken encoding (`cl100k_base`,
`o200k_base`, ...); results depend on the tokenizer — do not use as default
figures.

## Scenarios

| File | Workflow | Needs |
|---|---|---|
| `plan_only` | create_test_plan → analyze_test_plan | none |
| `manual_pipeline` | create → validate → run → analyze → check_slo | JMeter + SUT |
| `suite_pipeline` | create → run_test_suite | JMeter + SUT |
| `error_path` | bad args + missing file → tool errors | none |

## Sample results

The figures below come from `results/example.json` — **one illustrative run on
a specific machine**, not an official benchmark. The comparison point:
`run_test_suite` folds validate → run → analyze → SLO into 1 call.

| Workflow | Tool calls | Protocol bytes | Est. tokens | Wall time |
|---|---:|---:|---:|---:|
| `manual_pipeline` | 5 | 10.7 KB | 2.75K | 9.5s |
| `suite_pipeline` | 2 | 4.1 KB | 1.06K | 9.5s |
| `plan_only` | 2 | 4.3 KB | 1.09K | ~12ms |
| `error_path` | 2 | 2.5 KB | 0.63K | ~9ms |

![MCP protocol efficiency](../../docs/assets/mcp-efficiency.svg)

In this sample run, `run_test_suite` cut tool calls from 5 to 2 and reduced
**protocol bytes** by ~62% versus the manual workflow — same end-to-end
result, equal wall time because the JMeter subprocess dominates. These are
measurements from one environment; do not generalize to "reduces tokens by
X%".

## Measurement limits — read before quoting numbers

- **`est_tokens` is only a bytes/4 estimate.** The MCP server does not know
  which provider tokenizes responses, which pricing table applies, or whether
  the client compresses/filters context. Real tokens can only be measured
  client-side with the provider's usage report.
- Bytes are counted on the **wire JSON-RPC**, excluding transport overhead
  (stdio framing is newline — none). `content[].text` responses contain the
  JSON-stringified tool result — exactly what the client must read.
- Wall time includes the JMeter subprocess for run scenarios — it measures
  the **end-to-end workflow**, not pure MCP overhead. Only comparing
  `manual_pipeline` vs `suite_pipeline` under the same conditions is
  meaningful.
- Results depend on the machine (CPU, disk, JMeter version, plugin jars).
  Always record `binary`, `jmeter_detected`, rounds in the results file;
  `results/run.json` is local output and is not committed (see `.gitignore`).
- `results/example.json` is **illustrative** output from one specific
  machine — use it as a format reference, not official benchmark figures.

## Principles

- Never put provider tokens, client transcripts, private prompts, personal
  machine paths, credentials, or raw session logs here.
- New scenarios are added as JSON files under `scenarios/` — the runner picks
  them up automatically.
- This is a showcase/release benchmark, **not** a correctness test — it does
  not run under `go test ./...`.
