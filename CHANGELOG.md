# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
semantic versioning once the first public tag is cut.

## [Unreleased]

First public Go-only release. Everything below is the delta versus the last
committed state (`98e0741`).

### Added

- **Go-only runtime** — the Python implementation, oracle, packaging and
  lockfile were removed after migration. Compatibility is preserved through
  reviewed canonical JSON/JMX fixtures under `tests/golden/`; `docs/` is the
  public documentation set (English).
- **`prepare_test_plan` tool (22nd MCP tool)** — natural-language-friendly
  planner: compact schema (`name`/`target`/`workload`/`acceptance`) →
  deterministic normalization, validation and JMX generation, returning
  `ready`, structured `issues`/`questions`, `assumptions`, `warnings`,
  `requiredPlugins`, `normalized_plan` and `next.arguments` for
  `run_test_suite`. Unsupported or conflicting constraints produce
  clarification issues instead of silent drops.
- **Workload modes** — `closed` (fixed users + duration/loops), `open`
  (arrival rate `rps` in journey starts/s), `concurrency` (jpgc-casutg),
  `mixed` (per-journey scenario groups) and `smoke` (small defaults).
- **`workload.target_rps` + `rps_basis`** — fixed users plus a throughput
  goal is expressed as a closed-model shaping target via a TestPlan-scoped
  Throughput Shaping Timer (`jpgc-tst` reported in `requiredPlugins`).
  `rps_basis: "requests"` (default) shapes HTTP request starts/s;
  `"journeys"` treats the goal as journey iterations/s and converts it to
  an approximate sample-start rate. A target is never promised to be
  achieved — attainment is verified after the run.
- **Workload attainment stage in `run_test_suite`** — classifies the plan
  (`open` / `tst` / `mixed` / `none`) and reports `workload`
  (`status`/`kind`/`passed`/`peakRps`/`achievedRps`/`requestedCount`/
  `achievedCount`/`deviationPct`/`failedBucketCount`/`bucketSec`/
  `tolerancePct`). Measurable scope: exactly one Open Model group (arrival
  marker auto-derived, journey starts counted — not all HTTP samples) or
  exactly one plan-level TST. Everything else returns `NOT_EVALUATED`.
  Verdict precedence: pipeline `ERROR` → `ERROR`; SLO `FAIL` → `FAIL`;
  only `PASS`/`NO_SLO` downgrade to `INCONCLUSIVE` on workload `NOT_MET`
  or evaluator `ERROR`. Averages are compared against averages; peak is
  reported separately.
- **`expected_status` validation** — accepts a single integral HTTP status
  (100–599, number or numeric string). Composite/out-of-range/boolean/
  non-integral values are rejected with structured `INVALID_VALUE` issues
  before any JMX is written.
- **Launcher diagnostics in `run_test_suite`** — when JMeter fails to start
  (e.g. missing Java), the compact report surfaces the real launcher cause
  instead of a generic "no samples" note; `returncode` is included.
- **MCP submitter mTLS** — `submit_test`, `get_status`, and `cancel_test`
  support TLS/mTLS via `JMETER_MCP_TLS_CA`, `JMETER_MCP_TLS_CERT`, and
  `JMETER_MCP_TLS_KEY`, deriving tenant namespace identity from the client
  certificate URI SAN / CN / DNS SAN when `JMETER_COORDINATOR_PRINCIPAL_ID`
  is unset.
- **Linux orphan containment** — `internal/runner` wraps Linux child
  processes in a `PR_SET_PDEATHSIG` + process-group guardian (`kill -KILL 0`
  on parent death, verified via `SIGKILL` grandchild kill-tests) so child
  JMeter JVMs terminate if a parent worker dies unexpectedly.
- **CI Windows job** — `.github/workflows/ci.yml` runs `go vet`, `go build`,
  and `go test -p 1 ./...` on `windows-latest` alongside `ubuntu-latest`.
- **Eval harness** — `benchmarks/prepare-eval/run_eval.py` drives an
  OpenAI-compatible model against the live MCP server (tools-mode with the
  real `tools/list` schema, or json-mode), feeds server questions back for
  up to N rounds, checks expectations including XML-parsed per-sampler
  assertions, and records provenance hashes (`harness_sha256`,
  `cases_sha256`, `input_schema_sha256`, `instructions_sha256`,
  `git_rev`). Corpus: `tests/prepare_eval/cases.json` (29 cases, 5
  oracle-only) + `cases_holdout.json` (8 unseen prompts).
- **PRESERVE INTENT rule** — server instructions and the eval system prompt
  require keeping every stated constraint, never inventing values, and
  setting `allow_state_changing_requests` only on explicit user
  authorization.

### Changed

- Public docs, README, MCP tool descriptions and initialize instructions
  are English; the user journey (connect client → request test in chat →
  inspect report → detailed docs) is documented.
- npm packages and Docker image ship the Go binary only.
- `run_test_suite` summary distinguishes average vs peak throughput and
  uses `journey starts/s` units for open-model plans.

### Fixed

- **`policy.Safe` Windows junction & path hardening** — resolves Windows NTFS
  junctions (`fs.ModeIrregular`) across multi-level paths, uses `0o700`
  workdir permissions, and parses numeric caps strictly with
  `strconv.ParseInt`.
- **`JMETER_MCP_MAX_THREADS` fallback alignment** — non-positive or invalid
  values in `jmx.MaxThreads` fall back to the `500` default instead of
  clamping to `1`.
- **Open Model attainment** no longer errors on a missing arrival marker — the
  marker is derived from the sole open group's first HTTP sampler and still
  passes the evaluator's uniqueness/position/loop guards.
- Multiple or group-scoped TSTs classify as `mixed` → `NOT_EVALUATED`
  instead of evaluator `ERROR`.
- `peakRps` formatting handles integral values arriving as `int64`.

### Verification

- `gofmt`, `go vet`, `go build` clean across Linux and Windows;
  `go test -race` passes across `./cmd/...` and `./internal/...`;
  `go test -p 1 ./tests` passes including real JMeter 5.6.3 E2E and
  `MCP_JMETER_PLUGIN_E2E=1` plugin release gate.
- Oracle corpus: 29/29 via `TestPrepareEvalCorpus`.
- npm smoke (`win32-x64`): fresh install, MCP `initialize` / `tools/list`
  (22 tools), and clean stdio framing verified via `npm/smoke.js`.
