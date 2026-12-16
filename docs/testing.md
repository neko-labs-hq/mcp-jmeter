# Running tests

Fully Go suite — no Python, no package install required.

## Go (the only implementation)

```bash
go test -p 1 ./... -count=1
```

The `-p 1` flag runs packages sequentially because the suite spawns real
JMeter JVMs; full parallelism can exceed the paging file on low-RAM machines.
CI (`.github/workflows/ci.yml`) runs this command on Linux and Windows (where
JMeter is absent, real-JMeter tests self-skip) plus a dedicated
`linux-jmeter-e2e` job that downloads JMeter 5.6.3 (verified by SHA-512) and
runs real JMeter E2E tests on Ubuntu. Before considering work done:
`gofmt -w .`, `go vet ./...`, `go build ./...`.

### Fixture parity

`tests/` compares Go output against reviewed canonical fixtures in
`tests/golden/` (JSON for tool output, canonical JMX for plans). Fixtures were
frozen from the Python oracle before the Python implementation was removed —
they are the contract's source of truth; do not regenerate them casually:

```bash
go test ./tests -run 'Parity|Fixture|Canon' -count=1 -v
```

### Real-JMeter tests (auto-run when JMeter is present)

Most tests in `tests/` that need real JMeter (`JMETER_HOME`/`JMETER_BIN`)
self-skip when it is missing — they are **not** opt-in; they run automatically
as part of `go test ./...` on a machine with JMeter:

- `tests/e2e_test.go::TestE2ERealJMeter` — full pipeline (create → validate →
  run → analyze → report → log analysis) against a loopback HTTP server.
- `tests/real_jmeter_test.go` — closed model exact sample counts, open model
  arrivals, mixed `scenario_groups`, correlation flow (login → regex
  extractor → header token), and a `jpgc-tst` smoke test (skips when the
  plugin is absent).
- `tests/casutg_e2e_test.go`, `tests/client_e2e_test.go`,
  `tests/stdio_e2e_test.go`, `tests/async_e2e_test.go` — distributed/client
  E2E, also self-skipping.

To run just the real-JMeter set:

```bash
go test ./tests -run 'TestE2ERealJMeter|TestReal|TestCasutg|TestClientE2E|TestAsync' -count=1 -v
```

### Plugin E2E harness — opt-in release gate

The harness for third-party plugins (`jpgc-casutg`, `jpgc-tst`,
`bzm-parallel`, `jpgc-dummy`, in `tests/plugin_e2e_test.go`) **is** a true
opt-in: it only runs when `MCP_JMETER_PLUGIN_E2E=1` is set **before** the
test command, and needs JMeter plus specific plugin jars to verify real
semantics (concurrency, per-bucket RPS, overlapping requests, JTL reflecting
sampler config):

```powershell
$env:MCP_JMETER_PLUGIN_E2E = "1"   # set BEFORE running go test
$env:MCP_JMETER_PLUGIN_E2E_STRICT = "1"   # optional: SKIP becomes FAIL
go test ./tests -run TestPluginE2E -count=1 -v
```

`TestPluginE2EPrepareConcurrencyLifecycle` also exercises a plan generated
by `prepare_test_plan` using its default iterations. It checks that a short
hold terminates without a timeout, produces successful HTTP samples, and
leaves no new Java processes on Windows. This catches planner defaults that
structure-only tests cannot verify.

## MCP efficiency benchmark

`benchmarks/mcp-efficiency/` measures protocol surface (tool calls, bytes,
wall time, artifacts) — a showcase/release benchmark, **not** a correctness
test, and it does not run under `go test ./...`. The Python scripts there are
standalone measurement tooling (stdlib + optional tiktoken), not a runtime
dependency of the server. See `benchmarks/mcp-efficiency/README.md`.

## prepare_test_plan eval

`tests/prepare_eval/cases.json` is a shared corpus (natural-language prompt →
canonical tool arguments → expected outcome) verified deterministically by
`TestPrepareEvalCorpus` under `go test ./tests`. To measure how often a real
model emits correct arguments, run `benchmarks/prepare-eval/run_eval.py`
(`--oracle` for the no-LLM wiring check, or with `EVAL_LLM_*` env vars for a
live model). See `benchmarks/prepare-eval/README.md`.
