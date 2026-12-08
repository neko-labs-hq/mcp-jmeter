# Workload models: closed, open, and mixed

> **Easy path**: `prepare_test_plan` accepts a short schema
> (`workload.mode` = `closed` / `open` / `concurrency` / `mixed` / `smoke`),
> validates it, writes the `.jmx`, and returns `next` arguments for
> `run_test_suite`. Use `create_test_plan` directly only when you need
> parameters the planner does not expose.

`create_test_plan` supports three workload models. This document covers the
open model in detail (typed profile vs raw DSL) and mixed workloads via
`scenario_groups`.

## Planning from a short description

Use `prepare_test_plan` for the common path. For example, a client can turn
"20 users for two minutes, ramp over 30 seconds, GET /health, p95 under
500 ms" into:

```json
{
  "name": "prepare_test_plan",
  "arguments": {
    "name": "health-load",
    "target": {
      "base_url": "http://localhost:8080",
      "requests": [
        {"name": "health", "method": "GET", "path": "/health", "expected_status": 200}
      ]
    },
    "workload": {"mode": "closed", "users": 20, "ramp_sec": 30, "duration_sec": 120},
    "acceptance": {"max_p95_ms": 500}
  }
}
```

- `ready=false`: answer `questions` and correct the indicated fields. No JMX
  is written. Wrong-mode workload fields and unknown SLO fields are rejected
  rather than silently discarded.
- `ready=true`: the JMX was generated and checked by the builder. Read
  `assumptions`, `warnings` and `requiredPlugins`, then pass `next.arguments`
  to `next.tool` (`run_test_suite`). Runtime smoke validation happens there;
  preparing the plan does not launch JMeter or install plugins.
- `closed`: `users` plus either finite `loops` or `duration_sec`. Duration
  includes ramp time. `smoke` defaults to 2 users, a 1-second ramp and 15
  seconds; an explicit `loops` replaces the default duration.
  `target_rps` adds a throughput goal on top of fixed users via a
  Throughput Shaping Timer (`jpgc-tst` required). The default
  `rps_basis=requests` shapes sample starts directly. With
  `rps_basis=journeys`, the planner approximates the goal as a sample-start
  rate by multiplying `target_rps` by the number of configured requests
  per journey. For a supported TestPlan-scope TST, `workload.status`
  measures that sample-start profile. Journey starts and completions
  remain unverified. Actual throughput depends on users, response times,
  and think time. The planner requires a positive `target_rps` when
  `rps_basis` is supplied and a `duration_sec` for shaping. A closed
  journey inside `mixed` mode gets a group-scoped timer and reports
  `NOT_EVALUATED` for attainment.
- `open`: `rps` means **journey iterations started per second**, not aggregate
  HTTP request RPS. A journey containing three sequential requests at 10
  starts/second can produce approximately 30 HTTP requests/second. Use the
  lower-level Throughput Shaping Timer when the requirement is a profile of
  total sample starts instead. Core Open Model requires no `jpgc-tst` plugin.
- `concurrency`: requires `users` and `hold_sec`; defaults to 1 iteration per
  thread. CASUTG replaces completed threads during the active schedule and
  lets them drain afterwards. Explicit `iterations=0` is rejected by the
  planner because an infinite loop can outlive the hold. This rule also
  applies to concurrency journeys in `mixed` mode.
- Concurrency time values follow CASUTG's native `unit`: prefer `S` for
  seconds. With `unit=M`, both `ramp_sec` and `hold_sec` values mean minutes
  despite their legacy field names; specify `hold_sec` explicitly. The
  `duration_sec` alias is accepted only with `unit=S` and means hold time,
  excluding ramp.
- `mixed`: put each independent flow in `workload.journeys[]`, with its own
  `name`, `requests` and `workload`. Journey workload validation is identical
  to the corresponding standalone mode.

The planner does not establish whether an endpoint represents the intended
business action. The client still needs the real routes, authentication,
request data and success criteria. Unsupported advanced configuration can
be expressed through `create_test_plan`.

## Open Model: typed profile or raw DSL

`create_test_plan` accepts an open model via **exactly one of** (passing both
is rejected):

- `open_model_profile=[{start_rps, end_rps, duration_sec, distribution?}, ...]` —
  typed form, validated: finite non-negative rates, positive integer
  durations, continuous phases (previous phase's `end_rps` = next phase's
  `start_rps`), `distribution` is `random` (default), `even`, or `pause` when
  both rates are 0. At least one positive-rate phase is required.
- `open_model_schedule="rate(2/sec) even_arrivals(10 sec) rate(0)"` — JMeter's
  native DSL, kept for pre-existing schedules. Grammar follows the JMeter
  5.6.3 docs: initial rate defaults to 0; `rate(0)` may omit the unit;
  `random_arrivals(dur)` / `even_arrivals(dur)` / `pause(dur)`; a rate after a
  phase defines that phase's end rate; consecutive actions keep the rate;
  `/* */` and `//` comments are accepted. Unknown tokens (`__groovy`,
  functions…) are rejected, never emitted into the JMX.

Open model excludes every closed-model parameter: `stages`, `num_threads`,
`ramp_time_sec`, `duration_sec` together are an error rather than silently
ignored. `derived.model` reports `open (arrival rate)` with `durationSec` /
`peakRps` / `phaseCount` / `schedule` (compiled) for verification.

Two runtime characteristics of the Open Model Thread Group on JMeter 5.6.3:

- The log line `Starting 0 threads for group …` is **normal** — the open model
  group creates threads dynamically per arrival; that line is not a failure
  signal.
- Open Model plans run with `jmeterengine.force.system.exit=true`: JMeter
  leaves a housekeeping executor alive for ~60s after the test; without the
  property the process looks hung. Override by passing the property.

## Mixed workload: independent `scenario_groups`

`scenario_groups=[{name, model, …}, …]` runs multiple groups in parallel,
each with its **own flow, headers, variables, timers, managers, assertions,
CSV and transaction** — no more multiplying one shared flow across every
thread group:

```json
{
  "name": "create_test_plan",
  "arguments": {
    "file_name": "mixed.jmx",
    "host": "example.test",
    "scenario_groups": [
      {
        "name": "Buyers", "model": "closed",
        "num_threads": 20, "ramp_time_sec": 10, "loops": -1,
        "duration_sec": 300,
        "requests": [{"name": "buy", "path": "/buy"}],
        "throughput_shaping_schedule": [{"start_rps": 1, "end_rps": 1, "duration_sec": 300}]
      },
      {
        "name": "Browsers", "model": "open",
        "open_model_profile": [
          {"start_rps": 0, "end_rps": 2, "duration_sec": 60, "distribution": "even"},
          {"start_rps": 2, "end_rps": 2, "duration_sec": 240}
        ],
        "requests": [{"name": "browse", "path": "/catalog"}]
      }
    ]
  }
}
```

- `model` is required: `closed` (Thread Group), `open` (Open Model Thread
  Group), or `concurrency` (jpgc-casutg Concurrency Thread Group — staged
  ramp: `target_level` required, `ramp_up_sec`, `steps`, `hold_sec`,
  `iterations`, `unit` S/M; **requires the `jpgc-casutg` plugin**). Open
  groups reject rate timers (`throughput_per_min`,
  `precise_throughput_per_sec`, `throughput_shaping_schedule`,
  `sync_group_size`); closed/concurrency groups reject `open_model_*`;
  concurrency groups reject closed fields (`num_threads`, `loops`…). A
  closed/concurrency group may have **one** rate timer of its own; a
  TestPlan-scope rate timer combined with a local one (or any open group) is
  an error.
- Group names must be unique; `derived.model` reports `closed` / `open` /
  `mixed` with `scenarioGroupCount`, `closedPeakThreads` (time-combined peak
  concurrency of closed groups), and `openConcurrencyIsDynamic=true` when an
  open group exists. `serialize_threadgroups=false` lets groups truly run
  concurrently.
- Each group gets its own warnings (missing assertions, literal credentials…)
  prefixed with the group name; `requiredPlugins` is the union across groups
  (e.g. `jpgc-tst`).
- Passing `scenario_groups` together with `requests` / `stages` /
  `num_threads` / `parameterize=true`… is an ambiguity error, never silently
  merged.
