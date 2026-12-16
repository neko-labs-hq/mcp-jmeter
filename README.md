# mcp-jmeter

[![CI](https://github.com/neko-labs-hq/mcp-jmeter/actions/workflows/ci.yml/badge.svg)](https://github.com/neko-labs-hq/mcp-jmeter/actions/workflows/ci.yml)
[![npm version](https://img.shields.io/npm/v/@neko-labs-hq/mcp-jmeter)](https://www.npmjs.com/package/@neko-labs-hq/mcp-jmeter)
[![Docker GHCR](https://img.shields.io/badge/ghcr.io-neko--labs--hq%2Fmcp--jmeter-0969da?logo=docker&logoColor=white)](https://github.com/neko-labs-hq/mcp-jmeter/pkgs/container/mcp-jmeter)
[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

An MCP server for Apache JMeter. Add it to your MCP client and ask in plain
language — or import an existing cURL, OpenAPI/Swagger, or HAR capture — and
the agent generates JMX test plans, runs them through JMeter with live
progress updates, and reports results in chat, including percentiles computed
with the same LEGACY algorithm JMeter uses, so numbers agree with JMeter's own
dashboard on JMeter 5.6.3 over the same sample set.

Apache JMeter remains the execution engine; this server handles the MCP
interface: plan generation, import, validation, subprocess execution, result
analysis, and optional distributed execution.

![mcp-jmeter architecture and workflow](docs/assets/architecture.svg)

## Add to your MCP client

The client launches the server on your own machine — no VPS, open ports, or
manually started process. Add this to your client's MCP config (e.g.
`.mcp.json` or the client's equivalent `mcpServers` section):

```json
{
  "mcpServers": {
    "jmeter": {
      "command": "npx",
      "args": ["-y", "@neko-labs-hq/mcp-jmeter"],
      "env": {
        "JMETER_HOME": "<path-to-apache-jmeter>"
      }
    }
  }
}
```

Two things to know:

- The package name is **`@neko-labs-hq/mcp-jmeter`** (the `@neko-labs-hq` npm scope),
  not `mcp`.
- The npm package ships only the Go MCP binary and requires **Node.js ≥18**
  (with npm/npx) to launch. Running tests still needs a **JRE 17+ and Apache
  JMeter 5.6.3** on the same machine — point `JMETER_HOME` at the unpacked
  JMeter directory (or set `JMETER_BIN` to `bin/jmeter` / `bin/jmeter.bat`).
  The Docker option below bundles JRE + JMeter so nothing else is required.

## Run a test from chat

Prerequisite: an HTTP service listening at the target URL (e.g.
`http://localhost:8080/`). Ask your agent to verify the environment first
(`jmeter_info`), then run the test in plain language, e.g.:

> Run a smoke test against my local service: 5 threads, 10 iterations, GET
> http://localhost:8080/. Assert HTTP 200. Fail if p95 exceeds 2 seconds or
> errors exceed 1%.

The agent calls `prepare_test_plan`, asks for any missing details, then uses
the returned `next.arguments` with `run_test_suite` (validate → run → analyze
→ SLO in one call). It replies with a one-line `summary`:

```
PASS — 50 samples, error 0%, p95 12 ms, p99 30 ms, throughput 8.3 req/s. SLO: PASS
```

*Illustrative output; actual results depend on your target.*

No need to open the JMeter HTML report for the verdict. The full response
also carries structured fields for automation (`run_test_suite` schema —
other tools return their own):

```json
{
  "summary": "PASS — 50 samples, error 0%, p95 12 ms, p99 30 ms, throughput 8.3 req/s. SLO: PASS",
  "verdict": "PASS",
  "metrics": {"samples": 50, "errorPct": 0, "meanMs": 6, "p95": 12, "p99": 30, "throughputPerSec": 8.3},
  "slo": {"passed": true, "failed": []},
  "jtl": ".../smoke_20260101_120000.jtl",
  "artifacts": {"jtl": "...", "jmeter_log": "..."},
  "elapsedSec": 6.1
}
```

| Field | For | Meaning |
|---|---|---|
| `summary` | human readers in chat | one line: verdict + key metrics |
| `verdict` | both | `PASS` / `FAIL` (SLO) / `NO_SLO` / `INCONCLUSIVE` (SLO pass but requested load not measurably delivered) / `ERROR` (pipeline) |
| `metrics` | automation | samples, error%, mean, p50–p99, throughput |
| `slo` | automation | `passed` + `failed[]` checks that breached thresholds |
| `workload` | automation | `status` `MET`/`NOT_MET`/`NOT_EVALUATED`/`ERROR` — did the run deliver the requested arrival profile |
| `jtl`, `log`, `report`, `artifacts` | drill-down | paths to JTL, `jmeter.log`, HTML report |

Successful runs produce a JTL for analysis; `generate_html_report=true` adds
the full HTML dashboard as an optional drill-down artifact, and `detail=true`
returns per-stage output for debugging. `ok=true` means the pipeline
completed — the SLO condition is `slo.passed=true`.

## Features

- **Workload models**: closed (Thread Group), open (Open Model Thread Group,
  arrival-rate), and concurrency (jpgc-casutg) — plus `scenario_groups` for
  mixed workloads where each group has its own flow, headers, timers and
  assertions. Open model accepts either a typed `open_model_profile` or the
  raw `open_model_schedule` DSL (not both). Details:
  [`docs/workload-models.md`](docs/workload-models.md).
- **Plan elements**: assertions (Response/Duration/Size/JSONPath), extractors
  (JSON/Regex/Boundary), CSV Data Set, Cookie Manager, Transaction Controller,
  User Defined Variables, HTTP Cache/Auth/DNS managers, logic controllers
  (if/while/once/throughput/parallel), and 7 timer types. Details:
  [`docs/test-plan-elements.md`](docs/test-plan-elements.md).
- **23 MCP tools** covering the full lifecycle plus planning helpers,
  cURL/OpenAPI/HAR import (`import_test_plan`), JTL/log analysis, SLO checks,
  run comparison, throughput-profile verification, and live
  `notifications/progress` updates during long runs — catalog below.
- **Fail-closed sandbox**: every file path is confined to
  `JMETER_MCP_WORKDIR`; an optional host allow-list constrains targets.
- **Distributed mode (advanced)**: optional coordinator + workers with lease
  fencing and immutable, generation-scoped artifacts — see
  [`docs/distributed.md`](docs/distributed.md).

### Supported plugins

Install via `PluginsManagerCMD install <id>`; `list_plugins` reports
installed/missing/unknown per plugin:

| Plugin | Enables | Install |
|---|---|---|
| `jpgc-tst` | Throughput Shaping Timer — arbitrary RPS curves (ramp/hold/ramp-down) | `PluginsManagerCMD install jpgc-tst` |
| `jpgc-casutg` | Concurrency Thread Group — staged concurrency ramp via `model: "concurrency"` | `PluginsManagerCMD install jpgc-casutg` |
| `bzm-parallel` | Parallel Controller — child requests run concurrently (`logic_controllers` kind `parallel`) | `PluginsManagerCMD install bzm-parallel` (also pulls `jmeter-plugins-cmn-jmeter`) |
| `jpgc-dummy` | Dummy Sampler — canned responses without a real backend | `PluginsManagerCMD install jpgc-dummy` |

A missing plugin does not break core JMeter, but `validate_test_plan` /
`run_test` refuse **before launching the JVM** when the plan needs that
concrete class. Classpath diagnostics are covered in
[`docs/test-plan-elements.md`](docs/test-plan-elements.md).

## Configuration

| Variable | Meaning |
|---|---|
| `JMETER_HOME` | Directory of the unpacked `apache-jmeter-x.y.z` |
| `JMETER_BIN` | Or point directly at `bin/jmeter.bat` (Windows) / `bin/jmeter` |
| `JMETER_MCP_WORKDIR` | Sandbox working directory. Default `./jmeter_workspace` |
| `JMETER_MCP_ALLOW_RUN` | `0` disables run/validate/report entirely (analysis only) |
| `JMETER_MCP_ALLOWED_HOSTS` | Comma-separated host allow-list. Once set, `create_test_plan` rejects any other host. `.` prefix also matches subdomains: `.staging.local` |
| `JMETER_MCP_MAX_THREADS` | Per-group ceiling defaults to `500` when unset or `<= 0`. Setting a positive integer overrides that per-group ceiling and enables the cross-group peak-thread cap (also rejects open-model plans whose peak is dynamic) |
| `JMETER_MCP_MAX_DURATION_SEC` | Known-duration cap (opt-in). Plans with `loops=-1` and no `duration_sec` are rejected when the cap is set |
| `JMETER_MCP_MAX_CONCURRENT_RUNS` | Cap on concurrent JMeter JVMs **within one process** (default 2, always on). Over the cap → queue up to `JMETER_MCP_RUN_QUEUE_TIMEOUT_SEC` (default 120s) then error; when this env is explicitly set, the MCP tool additionally fails fast at admission instead of waiting. Applies to MCP tools and distributed workers alike |
| `JMETER_MCP_TOOLSET` | Server-side tool profile (`full` default = 23 tools, `core` = 6 tools, `minimal` = 3 tools, `analysis` = 9 read-only tools). Overridden by `--toolset` |

`JMETER_MCP_ALLOWED_HOSTS` is off by default (empty = unrestricted); set it
for unattended agents — see Security below. `requests[].path` must be a
relative path starting with exactly one `/`; absolute URLs and `//host/path`
are rejected so a path cannot override an allow-listed host.

## Tools

Most chat workflows need only three tools (`jmeter_info` → `prepare_test_plan` → `run_test_suite`). All 23 registered tools are listed below; see [`docs/api-contract.md`](docs/api-contract.md) for the full field-level contract.

| Tool | What it does |
|---|---|
| `jmeter_info` | Environment check: JMeter found? version, workdir, plugin status. Call first. |
| `prepare_test_plan` | High-level planner: short schema → validated `.jmx` + `next` args for `run_test_suite`. Preferred entry point. |
| `import_test_plan` | Imports cURL, OpenAPI/Swagger (JSON/YAML), or HAR 1.2 into a validated `.jmx` via `prepare_test_plan`; redacts sensitive headers to `${__P(...)}` by default. |
| `list_plugins` | Registry plugin status: installed/missing/unknown, class location, install command. |
| `plan_load_profile` | Thread count + ramp-up for a target RPS (Little's law). Runs nothing. |
| `plan_closed_model_curve` | Multi-step closed-model ramp curve → `stages` ready for `create_test_plan`. |
| `plan_open_model_curve` | Typed profile → Open Model schedule DSL. Runs nothing. |
| `create_test_plan` | Generates `.jmx` + derived numbers + config warnings. |
| `analyze_test_plan` | Inspects an existing `.jmx` for silent errors. Does not run JMeter. |
| `validate_test_plan` | Finite smoke test (1 thread/1 loop/timers off); GET/HEAD/OPTIONS only by default. |
| `run_test` | Runs `jmeter -n`, writes JTL, optionally builds the HTML dashboard. Supports `heap_mb`. |
| `run_test_suite` | One call: validate → run → analyze → workload attainment → SLO; `summary` + verdict + metrics + `workload` + artifacts. |
| `submit_test` | Uploads a JMX and schedules an async run on the coordinator. |
| `get_status` | Status and artifacts of an async job. |
| `cancel_test` | Requests cancellation of an async job. |
| `analyze_results` | Aggregate Report from JTL. LEGACY percentiles matching the dashboard. |
| `check_slo` | Compares results against thresholds → PASS/FAIL. |
| `list_failed_samples` | Groups failed samples by cause, including assertion `failureMessage`. |
| `compare_runs` | Compares two runs, shows which labels regressed. |
| `results_over_time` | Buckets by time interval to show trends. |
| `check_throughput_profile` | JTL samples/arrival starts vs RPS/TST curve or arrival rate. |
| `analyze_jmeter_log` | Reads `jmeter.log` for OOM, connection resets, plugin load errors. |
| `build_html_report` | Builds a dashboard from an existing JTL (`jmeter -g`). Supports `heap_mb`. |

### Reducing token usage

Two independent levers:

- **Fewer round trips**: `run_test_suite` collapses validate → run → analyze →
  SLO into one call instead of four separate tool calls (and emits live
  `notifications/progress` updates when the client supplies `progressToken`).
- **Smaller tool schema in context**: pass `--toolset=minimal` (3 tools:
  `jmeter_info`, `prepare_test_plan`, `run_test_suite`), `--toolset=core` (6
  tools: adds `import_test_plan`, `list_failed_samples`, `compare_runs`), or
  `--toolset=analysis` (9 read-only tools), or set `JMETER_MCP_TOOLSET` in
  `env` — removing unused schemas from `tools/list` on **every** MCP client.

Filtering reduces schema surface (`--toolset=minimal` cuts `tools/list` from **21.0 KB to 10.8 KB**, **−48.8%**, and `--toolset=analysis` to **3.2 KB**, **−84.6%**); it does not by itself reduce the number of calls — use `run_test_suite` for that.

![MCP toolset schema size comparison](docs/assets/toolset-savings.svg)

## Alternative installs

### Docker all-in-one

`deploy/Dockerfile.mcp` bundles JRE + JMeter 5.6.3 + the MCP server — nothing
else needs installing on the host. Multi-arch images (`linux/amd64`,
`linux/arm64`) are published to GHCR on release tags (`ghcr.io/neko-labs-hq/mcp-jmeter`),
or you can build locally:

```bash
docker build -f deploy/Dockerfile.mcp -t mcp-jmeter:aio .
```

Register the container. Note: `env` in this config sets variables for the
`docker` CLI process — container configuration goes in `args` via `-e`:

```json
{
  "mcpServers": {
    "jmeter": {
      "command": "docker",
      "args": [
        "run", "-i", "--rm",
        "-v", "/path/to/perf-workspace:/work",
        "-e", "JMETER_MCP_WORKDIR=/work",
        "mcp-jmeter:aio"
      ]
    }
  }
}
```

The bind mount is where plans, JTLs and reports land — use your own host
directory. Inside the container, `localhost` is the container itself: if
your system under test runs on the Docker host, target
`host.docker.internal` instead of `localhost` in your test plan (works on
Docker Desktop for Windows/macOS; on Linux Docker Engine you may need to
configure the host gateway explicitly, e.g. `--add-host=host.docker.internal:host-gateway`).

### From source

See [Development, documentation & license](#development-documentation--license)
below — `go build -o bin/mcp-jmeter ./cmd/mcp-jmeter` (Windows:
`bin/mcp-jmeter.exe`), then register the binary by absolute path.

## Support & limitations

| Item | Status |
|---|---|
| Windows local runner | **Verified** — real E2E, process containment via Job Objects |
| Linux local runner | **Verified** — real JMeter 5.6.3 E2E verified in Ubuntu CI; orphan containment (`Pdeathsig` + process-group guardian) verified on Linux |
| macOS local runner | Build-only — build target exists, no E2E run |
| Linux worker (distributed) | **Verified containment** — `PR_SET_PDEATHSIG` + process-group guardian kills grandchildren on worker `SIGKILL` (verified on WSL2 Linux) |
| Non-Linux POSIX worker (macOS/BSD) | **Not production-ready** — orphan containment not equivalent to Windows Job Objects / Linux `Pdeathsig` |
| JMeter | **5.6.3 verified** |
| JRE | 17 recommended |
| Plugin E2E (release gate) | `jpgc-casutg`, `jpgc-tst`, `bzm-parallel`, `jpgc-dummy` — semantics verified |
| Distributed | Single coordinator, non-HA — pilot scope |
| npm package | **Published** — `@neko-labs-hq/mcp-jmeter` |

Terminology: *verified* = has a real executed test; *supported* = complete
code path; *build-only* = compiles but runtime unverified.

## Efficiency benchmark

[`benchmarks/mcp-efficiency/`](benchmarks/mcp-efficiency/README.md) measures
tool calls, protocol bytes, wall time, and artifacts — comparing the manual
multi-call workflow vs `run_test_suite` on success and failure paths,
median/p95 over multiple interleaved rounds. Provider-neutral: bytes are the
primary metric; tokens are only a bytes/4 heuristic (or opt-in tiktoken).

In the sample run (`results/example.json`), `run_test_suite` cuts the
workflow from **5 tool calls to 2** and reduces JSON-RPC protocol bytes from
**10.7 KB to 4.1 KB (~62%)** with identical end-to-end results (illustrative
single-machine measurement; not a universal token-savings guarantee).

![MCP protocol efficiency](docs/assets/mcp-efficiency.svg)

## Troubleshooting

| Error / symptom | Fix |
|---|---|
| `jmeter not found` / `jmeter_info` reports missing | Set `JMETER_BIN` (point at `bin/jmeter[.bat]`) or `JMETER_HOME` |
| Missing plugin (`CannotResolveClass`, precheck fail) | `list_plugins` for status → `PluginsManagerCMD install <id>`; `bzm-parallel` also needs `jmeter-plugins-cmn-jmeter` |
| `JMETER_MCP_ALLOW_RUN=0` blocks run/validate/report | By design — unset it or set `1` if you need to run |
| Verdict `FAIL` | Test ran but missed SLO — read `slo.failed[]` for which check breached |
| Verdict `INCONCLUSIVE` | SLO passed, but the run did not measurably deliver the requested arrival profile — inspect `workload.status` and `workload.deviationPct` |
| Verdict `ERROR` | Pipeline/runtime error (JMeter crash, corrupt JTL, storage) — read `error` + `stage`, `detail=true` for per-stage output |
| `ok=false`, 0 samples | Check scheduler/`loops`/`duration_sec`, sampler enabled, target reachable; `analyze_jmeter_log` for `jmeter.log` |
| `build_html_report` / `run_test -e` OOM | Increase `heap_mb` (large JTLs are loaded entirely into the JVM heap) |
| JMeter hangs after test ends | Open Model plans need `jmeterengine.force.system.exit=true` — set by default; other hangs see `docs/runtime-notes.md` |
| Path/host rejected | All paths must be inside `JMETER_MCP_WORKDIR`; hosts must be in `JMETER_MCP_ALLOWED_HOSTS` when set |

## Security

- **Sandbox**: every path is forced inside `JMETER_MCP_WORKDIR`; JMX is
  re-read before running and the host allow-list is checked in
  `create_test_plan`, `validate_test_plan`, `run_test`, and `submit_test`.
- **Run gate**: `JMETER_MCP_ALLOW_RUN=0` switches to analysis-only mode.
- **JMX code execution**: JSR223/BeanShell/OS Process are flagged by
  `analyze_test_plan`; distributed workers block them fail-closed via
  `internal/jmxpolicy`. Local execution accepts existing JMX files — run only
  trusted plans.
- **Load tests generate real traffic**: run them only against systems you are
  authorized to test; set `JMETER_MCP_ALLOWED_HOSTS` for unattended agents.
- **JMX/JTL are plaintext**: literal credentials are a permanent leak — use
  `${__P(token,)}`; `create_test_plan` warns about literal auth headers.
- **Distributed**: workers reject unsafe JMX by default; heartbeat/complete
  must match `attempt`+`leaseToken`; Windows uses Job Objects and Linux uses a
  `Pdeathsig` + process-group guardian for orphan containment, while
  non-Linux POSIX (macOS/BSD) still lacks equivalent containment.
- Full threat model: "Threat model" in
  [`docs/runtime-notes.md`](docs/runtime-notes.md) and `SECURITY.md`.

## Development, documentation & license

| File | Contents |
|---|---|
| [`docs/api-contract.md`](docs/api-contract.md) | Tool/field contract and frozen compatibility rules |
| [`docs/distributed.md`](docs/distributed.md) | Coordinator/worker: lifecycle, fencing, quota, retention |
| [`docs/workload-models.md`](docs/workload-models.md) | Open model typed/DSL, mixed `scenario_groups` |
| [`docs/test-plan-elements.md`](docs/test-plan-elements.md) | Generatable plan elements + deliberate limits |
| [`docs/validation.md`](docs/validation.md) | How `validate_test_plan` runs finitely |
| [`docs/runtime-notes.md`](docs/runtime-notes.md) | LEGACY percentile, heap, assertions, threat model |
| [`docs/testing.md`](docs/testing.md) | How to run every test suite + plugin E2E gate |
| [`benchmarks/mcp-efficiency/`](benchmarks/mcp-efficiency/README.md) | Protocol-surface benchmark + sample results |
| [`VERIFICATION.md`](VERIFICATION.md) | How each technical constant was verified |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | Build, test, and release packaging (`npm/`, `scripts/release.sh`) |

Build from source (Go 1.25+, see `go.mod`; run from the repo root):

```bash
go build -o bin/mcp-jmeter ./cmd/mcp-jmeter      # Linux/macOS
go build -o bin/mcp-jmeter.exe ./cmd/mcp-jmeter  # Windows
```

Register the built binary by absolute path (`bin/` is not on PATH).

Tests are fully Go — no Python required:

```bash
go test -p 1 ./... -count=1   # unit + fixture parity + e2e (skips if JMeter missing)
```

Output is compared against canonical fixtures in `tests/golden/` (reviewed
and frozen from the Python oracle before it was removed). Details:
[`docs/testing.md`](docs/testing.md).

## License

MIT.
