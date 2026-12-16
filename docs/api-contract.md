# API Contract — mcp-jmeter

Contract of the MCP server (`internal/server`), frozen from the original
Python implementation (`jmeter_mcp/server.py` — since removed). Canonical
fixtures in `tests/golden/` are the source of truth: Go JSON output must match
fixtures on field names, data types, and semantics — deviations only at the
points explicitly listed under "Known differences".

## General conventions

- Every tool returns `{"ok": true, ...}` on success,
  `{"ok": false, "error": "<msg>"}` on failure. `error` carries a legacy
  error-type prefix: `ValueError:`, `JmxBuildError:`, `PolicyError:`,
  `ThroughputProfileError:`, `FileNotFoundError:`, …
- Field names keep the original snake_case/camelCase spelling — e.g.
  `jtlPath`, `sampleCount`, `errorPct`, `p95Baseline`.
- `null`/`[]` must match the original semantics: empty lists marshal as `[]`,
  NOT `null`.
- Rounding: original `round(x, n)` = **half-to-even** (banker's). Go uses
  `math.RoundToEven` — NOT `math.Round`.
- Floats embedded in messages/fields use Python `str(float)`: `20.0`, not
  `20`. Floats in float-typed JMX props (`doubleProp`, `FloatProperty`,
  `RandomTimer.range`) are also written as `str(float)` → `5.0`, `200.0`.
- Percentiles: commons-math3 LEGACY (`p/100*(n+1)`, clamped at the edges,
  linear interpolation). Defaults `[90, 95, 99]` for `analyze_results`;
  `[95]` for `results_over_time`.

## 23 tools

| # | Tool | Purpose | Main inputs |
|---|------|---------|-------------|
| 1 | `jmeter_info` | Environment info | — |
| 2 | `prepare_test_plan` | High-level planner (Go-only): short schema → validated .jmx + `next` args for `run_test_suite`; modes closed/open/concurrency/mixed/smoke | `name`, `target` (`base_url` or `host`/`protocol`/`port`, `requests` with `expected_status`, headers, timeouts, redirects, think_time, managers), `workload` (`mode`, `users`/`rps`/`target_rps`+`rps_basis`, `ramp_sec`, `duration_sec`/`loops`/`hold_sec`, `steps`, `iterations`, `unit`, `distribution`, `journeys`), `acceptance` (SLO thresholds), `allow_state_changing_requests` |
| 3 | `list_plugins` | Registry plugin status | — |
| 4 | `create_test_plan` | Generate .jmx | `file_name`, `host`, `requests`, `num_threads=10`, `ramp_time_sec=10`, `loops=1`, `duration_sec`, `protocol=https`, `port`, `headers`, `think_time_ms`, `think_time_range_ms`, `think_time_distribution=uniform`, `throughput_per_min`, `calc_mode`, `overwrite=false`, `parameterize`, `assertions`, `csv_data_sets`, `use_cookie_manager`, `cookie_clear_each_iteration`, `transaction_name`, `stages`, `open_model_schedule`, `open_model_profile`, `open_model_random_seed=0`, `open_model_on_sample_error=continue`, `connect_timeout_ms=5000`, `response_timeout_ms=30000`, `follow_redirects=true`, `auto_redirects=false`, `use_keepalive=true`, `user_variables`, `precise_throughput_per_sec`, `precise_period_sec=3600`, `throughput_shaping_schedule`, `sync_group_size`, `sync_timeout_ms=0`, `cache_manager`, `auth_manager`, `dns_cache_manager`, `logic_controllers`, `scenario_groups` |
| 5 | `analyze_test_plan` | Static .jmx inspection | `jmx_file` |
| 6 | `validate_test_plan` | 1-thread smoke run | `jmx_file`, `properties`, `timeout_sec=300`, `allow_state_changing_requests=false` |
| 7 | `run_test` | Non-GUI JMeter run | `jmx_file`, `jtl_name`, `generate_html_report=false`, `properties`, `timeout_sec=1800`, `heap_mb` |
| 8 | `run_test_suite` | Go-only: validate → run → analyze → check SLO in one call; compact output by default, `detail=true` for per-stage detail | `jmx_file`, `jtl_name`, `properties`, `timeout_sec=1800`, `validate_timeout_sec=300`, `heap_mb`, `generate_html_report=false`, `allow_state_changing_requests=false`, `percentiles`, `max_p95_ms`, `max_p99_ms`, `max_error_pct`, `min_throughput_per_sec`, `max_mean_ms`, `per_label=false`, `detail=false` |
| 9 | `submit_test` | Async job via coordinator | `jmx_file`, `jtl_name`, `generate_html_report=false`, `properties`, `timeout_sec=1800`, `heap_mb`, `idempotency_key`, `max_attempts=3` |
| 10 | `get_status` | Job status + artifacts | `job_id` |
| 11 | `cancel_test` | Cancel job (idempotent) | `job_id` |
| 12 | `analyze_results` | Aggregate report | `jtl_file`, `percentiles` (default `[90,95,99]`), `max_labels=30`, `log_file` (Go-only: attaches an `assessment` verdict — output gains this key when passed) |
| 13 | `results_over_time` | Time series | `jtl_file`, `granularity_sec=60`, `percentiles` (default `[95]`) |
| 14 | `check_throughput_profile` | TST vs actual / Open Model arrivals | `jmx_file`, `jtl_file`, `bucket_sec=10`, `tolerance_pct=10`, `arrival_marker_label` |
| 15 | `build_html_report` | JMeter dashboard | `jtl_file`, `report_dir_name`, `heap_mb` |
| 16 | `plan_load_profile` | Suggest threads for RPS | `target_rps`, `avg_response_time_ms`, `think_time_ms=0`, `duration_sec=600`, `ramp_share=0.2` |
| 17 | `plan_closed_model_curve` | Split closed-model stages | `peak_threads`, `duration_sec=600`, `steps=5`, `ramp_time_sec=30`, `hold_time_sec=60`, `name_prefix="Stage"` |
| 18 | `plan_open_model_curve` | Open-model schedule | `phases` |
| 19 | `check_slo` | Threshold evaluation | `jtl_file`, `max_p95_ms`, `max_p99_ms`, `max_error_pct`, `min_throughput_per_sec`, `max_mean_ms`, `per_label=false` |
| 20 | `list_failed_samples` | Group errors by cause | `jtl_file`, `max_groups=20`, `max_examples_per_group=3` |
| 21 | `compare_runs` | Compare two runs | `baseline_jtl`, `candidate_jtl`, `regression_multiplier=1.10`, `regression_absolute_ms=20.0`, `max_labels=30` |
| 22 | `analyze_jmeter_log` | Read jmeter.log | `log_file`, `max_lines=40` |
| 23 | `import_test_plan` | Import cURL, OpenAPI/Swagger (JSON/YAML), or HAR 1.2 into `.jmx` via `prepare_test_plan` | `name`, `source` or `source_file`, `format=auto`, `base_url`, `file_name`, `workload`, `acceptance`, `redact_secrets=true`, `exclude_static=true`, `include_paths`, `include_methods`, `max_requests=25`, `overwrite=false` |

The three async tools (9–11) are Go-only by original design — they had no
counterpart in the Python implementation; they need `JMETER_COORDINATOR_URL`
(+ `JMETER_COORDINATOR_TOKEN` or submitter credentials). See
`docs/distributed.md`.

`run_test_suite` is a Go-only, additive tool: it calls `validate_test_plan`,
`run_test`, `analyze_results`, the workload-attainment check and
`check_slo` internally so sandbox, allow-list and `JMETER_MCP_ALLOW_RUN` all
still apply. Default output includes `summary` (one-line verdict + metrics),
verdict, JTL/log/report paths (`jtl`, `log`, `report`, `artifacts`), key
metrics, `workload` and SLO; `detail=true` returns per-stage output.

The `workload` stage compares achieved vs requested load for plans that
declare a measurable arrival profile (single Open Model group or a
Throughput Shaping Timer profile): `status` is `MET`, `NOT_MET`,
`NOT_EVALUATED` (closed scheduler / concurrency hold / mixed profiles — no
arrival target measurable from JTL) or `ERROR`. `NOT_MET` or `ERROR`
downgrades a would-be `PASS`/`NO_SLO` verdict to `INCONCLUSIVE`, so a run
that never reached the requested rate cannot be reported as a clean pass.
`NOT_EVALUATED` does not downgrade — there is simply no measurable target
(closed scheduler, concurrency hold, or mixed/multi-TST profiles).

Comparison is average-vs-average (`achievedCount/totalDurationSec` vs
`requestedCount/totalDurationSec`); `peakRps` is informational only. For
Open Model plans the marker label is derived from the JMX (first HTTP
sampler of the single open group) and counts **journey starts**. TST
attainment counts **sample starts**. When `prepare_test_plan` converts
`rps_basis=journeys` into a TST rate, `MET` confirms only the resulting
sample-start profile. Journey starts and completions remain unverified.
The same evaluation is available standalone via `check_throughput_profile`.

`prepare_test_plan` is a Go-only, additive planner: it maps the short
`name`/`target`/`workload`/`acceptance` schema onto `create_test_plan`
arguments, writes the `.jmx`, and returns `next` (`run_test_suite` +
arguments). It never runs a test. Missing required info returns
`{"ok": true, "ready": false, "missing": [...], "conflicts": [...],
"questions": [...]}` — each issue carries `code`/`field`/`reason`/`fix`.
`create_test_plan` remains the escape hatch for advanced parameters.

Planner validation rejects wrong-mode workload fields, invalid/unknown SLO
thresholds, and non-boolean `allow_state_changing_requests` values before
writing JMX. Standalone modes and mixed journeys use the same workload
mapping. Concurrency defaults to finite `iterations=1`; `iterations=0` is
rejected by the planner so threads can drain after hold. Open-model `rps`
counts journey starts, not total HTTP sample starts. See
[`workload-models.md`](workload-models.md) for a complete planner example and
time-unit semantics. These planner checks do not change the low-level
`create_test_plan` contract.

`create_test_plan.requests[]` requires `name` (the JTL label), `path`,
`method`; an empty `name` is rejected with `JmxBuildError` to avoid blank
sample labels.

`submit_test.idempotency_key` is a safe replay key: same key + same payload
returns the existing job; reusing the key with a different JMX/options gets
HTTP 409 from the coordinator.

## Compatibility rules

1. **Required fields keep their original names**: every key in the JSON
   output keeps the frozen spelling (including JMeter's own misspelled
   `Asserion.test_strings` property in the JMX).
2. **Defaults follow the original signature**, not "what seems reasonable":
   e.g. `connect_timeout_ms` defaults to `5000`, `response_timeout_ms` to
   `30000` — only an explicit `null` means infinite.
3. **`parameterize`**: `null`/unset → auto True when there is exactly 1 closed
   thread group and no open model. `True` + multiple groups → error.
4. **Open Model**: `OpenModelThreadGroupSpec.name` defaults to
   `"Open Model Thread Group"`. The `tg` placeholder uses `name="unused"`.
5. **Stage TG**: `same_user_on_next_iteration=true`,
   `on_sample_error="continue"`, `name="Stage N"`; `loops` defaults to `-1`
   with `duration_sec`, otherwise `1`.
6. **JMeter enums**: keep exact ordinals (`CalcModes`, `ThroughputStyles`,
   `AssertionField`, `MatchTypes`).
7. **Sandbox**: every file path resolves through `policy.Safe` inside
   `JMETER_MCP_WORKDIR`; path traversal is rejected.
8. **Host guard**: empty/unset `JMETER_MCP_ALLOWED_HOSTS` → all hosts allowed;
   once set → fail-closed. `.` prefix matches subdomains.
9. **`run_test`/`validate_test_plan`/`run_test_suite`/`build_html_report`**:
   blocked when `JMETER_MCP_ALLOW_RUN` is off. Concurrency has two layers: the
   semaphore in `internal/runner` is always on (default 2 JVMs/process, queue
   up to `JMETER_MCP_RUN_QUEUE_TIMEOUT_SEC`=120s then error — applies to the
   worker executor too); setting `JMETER_MCP_MAX_CONCURRENT_RUNS` adds an MCP
   admission fast-fail layer (over cap → immediate error, no queueing).
10. **JTL names**: Go generates `<stem>_<ts>_<rand8>.jtl` (hardening) —
    different from the original Python naming, but the contract only requires
    the `jtlPath` field to be correct.

## Known differences (accepted)

- **`user_variables`/`headers` order**: the original Python kept dict
  insertion order; Go maps lose order so output is emitted in deterministic
  sorted order. JMeter semantics unchanged; canonical comparison picks sorted
  keys.
- **`create_test_plan` does not accept `transaction_parent`/`transaction_include_timers`**
  (per the original contract — only `scenario_groups` has them).
- **`jmeter_info`**: has extra diagnostic fields (e.g. `go` version); contract
  fields are unchanged.
- **`run_test` command line**: fixed argument order; `-J` props sorted
  deterministically.
- **Error messages**: match on common branches (verified by fixtures); some
  rare branches may differ in detail but keep the error-type prefix and
  `ok:false`.

## Fixture testing

- `tests/golden/*.jmx.json`: canonical JMX (tag, sorted attrs, text,
  recursive children) — 14+ `create_test_plan` scenarios.
- `tests/golden/*.json`: JSON output of the analysis/planning tools — deep
  compared with 1e-6 float tolerance.
- `tests/error_parity_test.go`: error messages match verbatim on selected
  branches.
- `tests/e2e_test.go`: real pipeline with JMeter 5.6.3 — create → validate →
  run → analyze → report → log analysis.
