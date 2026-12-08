# Test plan elements and deliberate limits

Details of the elements `create_test_plan` can generate, and what the package
deliberately does not support. All property names verified against real
JMeter 5.6.3.

## Generatable test plan elements

- **Thread Group** (closed model) and **Open Model Thread Group** (open model,
  built-in since JMeter 5.5 — equivalent to k6's `ramping-arrival-rate`)
- **Assertions**: Response / Duration / Size / JSONPath — at plan or sampler
  level
- **Extractors**: JSON / Regex / Boundary — for login → token → API flows
- **CSV Data Set Config**, **HTTP Cookie Manager**, **Transaction Controller**
- **User Defined Variables** at plan level (`user_variables`), referenced as
  `${name}` in path/body/headers
- **Config elements** (`cache_manager` / `auth_manager` / `dns_cache_manager`):
  | Config | Parameters | Use when |
  |---|---|---|
  | HTTP Cache Manager | `cache_manager={clear_each_iteration?, use_expires?, max_size?}` | simulating browser cache — later iterations served from cache, closer to real users |
  | HTTP Authorization Manager | `auth_manager={authorizations:[{url, username?, password?, domain?, realm?, mechanism?}]}` | attaching credentials per URL. `mechanism`: BASIC/DIGEST/KERBEROS/BASIC_DIGEST. Warns on literals |
  | DNS Cache Manager | `dns_cache_manager={static_hosts:[{name, address}], clear_each_iteration?}` | pinning a host to an IP to hit one node behind a LB; or re-resolving DNS each iteration to spread across round-robin |
- **Logic controllers** (`logic_controllers=[{kind, requests:[...], ...}]`) —
  wrap samplers by condition, changing tree structure (samplers live inside
  the controller's hashTree):
  | `kind` | Parameters | Use when |
  |---|---|---|
  | `if` | `condition`, `evaluate_all?`, `use_expression?` (default True → `__jexl3`) | run the request group only when the condition holds |
  | `while` | `condition` (`LAST` or empty = until the last sampler fails) | loop the request group until the condition turns false |
  | `once` | (none) | run only on the first iteration — one-time login flows |
  | `throughput` | `style` (`percent`/`count`), `throughput`, `per_thread?` | let only a % (or count) of iterations run the request group |
  | `parallel` | `count_limit?` (>0 = cap on parallel branches, maps to the plugin's `LIMIT_MAX_THREAD_NUMBER`/`MAX_THREAD_NUMBER`; 0 = unlimited), `generate_parent_sample?` | run child requests **in parallel** — simulating a browser fetching page/assets concurrently. **Requires the `bzm-parallel` plugin** (Blazemeter Parallel Controller & Sampler): `PluginsManagerCMD install bzm-parallel` |

  A plan with requests only inside controllers is still valid; at the raw
  builder layer you must pass `requests=[]` explicitly. MCP
  `create_test_plan` already normalizes this list and counts wrapped requests
  in `configuredSamplerCount`, assertion/header warnings. For
  If/Once/Throughput, `samplersPerIteration` and `totalSamplesUpperBound` are
  documented as upper bounds; for While the iteration count is dynamic so the
  tool returns `samplersPerIterationIsDynamic`/`totalSamplesIsDynamic` instead
  of inventing a finite bound.
- **Timers** (7 types, all callable from the tool):
  | Timer | `create_test_plan` parameters | Use when |
  |---|---|---|
  | Constant | `think_time_ms` | fixed think time |
  | Uniform Random | `think_time_ms` + `think_time_range_ms` | evenly spread think time (default) |
  | Gaussian Random | plus `think_time_distribution="gaussian"` | think time clustered around the mean, no hard cap |
  | Constant Throughput | `throughput_per_min` + `calc_mode` | pacing per minute |
  | Precise Throughput | `precise_throughput_per_sec` + `precise_period_sec` | Poisson-style arrivals, closer to real traffic |
  | Synchronizing | `sync_group_size` + `sync_timeout_ms` | gather threads to fire simultaneously for a spike |
  | **Throughput Shaping** | `throughput_shaping_schedule=[{start_rps, end_rps, duration_sec}, ...]` | arbitrary RPS curve (ramp/hold/ramp-down). **Requires the `jpgc-tst` plugin**: `PluginsManagerCMD install jpgc-tst`. The timer only SLOWS sample starts, it does not create threads — too few threads means actual RPS falls below target with no error. |

  Example combining a concurrency curve and an RPS curve:

  ```json
  {
    "name": "create_test_plan",
    "arguments": {
      "host": "example.test",
      "requests": [{"name": "step", "path": "/step", "method": "GET"}],
      "stages": [
        {"num_threads": 20, "ramp_time_sec": 10, "loops": -1, "duration_sec": 210},
        {"num_threads": 30, "ramp_time_sec": 20, "loops": -1, "duration_sec": 180}
      ],
      "throughput_shaping_schedule": [
        {"start_rps": 0,  "end_rps": 50, "duration_sec": 60},
        {"start_rps": 50, "end_rps": 50, "duration_sec": 120},
        {"start_rps": 50, "end_rps": 0,  "duration_sec": 30}
      ]
    }
  }
  ```

  After running, call:

  ```json
  {
    "name": "check_throughput_profile",
    "arguments": {
      "jmx_file": "plan.jmx",
      "jtl_file": "plan_20260731_120000.jtl",
      "bucket_sec": 10,
      "tolerance_pct": 10
    }
  }
  ```

  `ok=true` only means the analysis ran; read `passed`. Each bucket uses exact
  integration of the linear ramp and passes when
  `abs(achieved-requested) <= max(1 sample, requested*tolerance_pct/100)`.
  Top-level `passed` additionally requires **every phase**, the whole-profile
  total, and a no-samples-after-profile check to pass — so a bucket's 1-sample
  floor cannot hide a long under-delivery stretch.

  The JTL is read strictly: missing/malformed timestamp, elapsed, or success
  fails the analysis instead of silently dropping rows; UTF-8 BOM is
  accepted and labels keep their whitespace. Failed HTTP samples still count
  as sample starts; synthetic Transaction Controller samples are excluded.
  TST at TestPlan scope is rejected when there is an enabled non-HTTP
  sampler, `TransactionController.parent=true`, colliding labels, or a
  profile starting with an all-0-RPS phase — the JTL cannot align/divide
  samples confidently in those cases.

  The tool assumes `sampleresult.timestamp.start=true`. Since the JTL does
  not store exactly when `testStarted` fired, the zero mark is the first
  matching HTTP sample, so pre-first-sample under-delivery is not measurable.
  Requested counts integrate the ideal continuous curve, while the plugin
  updates rates on whole-second ticks; near phase boundaries slight drift is
  possible. `create_test_plan` warns if a group uses finite loops because the
  timer cannot keep the group alive for the whole profile; use `loops=-1`
  with a `duration_sec` covering the profile and always re-check with
  `check_throughput_profile`. Empty/negative/NaN/wrong-duration profiles are
  rejected by both creator and analyzer.

  For the Open Model Thread Group, the same tool compares **arrival rate**
  (iteration starts), not sample starts — pass `arrival_marker_label` naming
  exactly **one** HTTP sampler chosen as the marker (the group's first
  sample, run exactly once per iteration, not under a dynamic controller,
  HTTP-only plan, main loop = 1, no Transaction Controller label collision).
  A multi-request flow at 10 iterations/s produces ~50 HTTP samples/s:
  **do not** count every HTTP request as a new arrival. Failed marker samples
  still count as arrivals. The result reports `arrivalMarkerLabel`, the zero
  mark is the first matching marker sample, and the target unit is "iteration
  starts per second".
- **Sampler timeouts**: `connect_timeout_ms` / `response_timeout_ms`,
  defaulting to `5000` / `30000` — the same values shipped in
  `bin/templates/build-web-test-plan.jmx`. `null` means **infinite** (JMeter's
  default when the field is empty). Also `follow_redirects` /
  `auto_redirects` / `use_keepalive`. Settable at plan level or overridden per
  request.

## Deliberately NOT supported

Not missing — design decisions:

| Not supported | Why |
|---|---|
| Raw JMX / arbitrary elements | Would lose every check listed below. |
| `JSR223`, `BeanShell`, `OS Process Sampler` | Arbitrary code execution — would turn the MCP server into a remote command-execution channel. |
| Arbitrary nested controllers | Supported controllers are single-level (if/while/once/throughput/parallel wrapping a sampler group); arbitrary recursive controller trees are deferred rather than accepting unverifiable structures. |
| Listeners in generated JMX | The most common cause of `OutOfMemoryError` in non-GUI runs. |
| Distributed `-r` / `-R` | Controlling other machines from an automated tool. |
| Launching the GUI | The GUI is for authoring tests, not measuring. |
| Parsing stdout for metrics | Metrics are read from JTL with JMeter's exact algorithm. |
| "Retry until pass" / auto-relaxed thresholds | A test that relaxes its own thresholds until green measures nothing. |
| WebSocket / gRPC / JDBC / JMS / TCP and other non-HTTP samplers | Not yet expanded; the package stays HTTP(S)-focused. |
| Plugins outside the registry (`jpgc-tst`, `jpgc-casutg`, `bzm-parallel`, `jpgc-dummy`) — PerfMon, WebSocket, HTTP/2… | No third-party plugin dependencies beyond the supported set. |
| Auto-installing plugins | Plugin detection (`internal/plugins`, surfaced via `list_plugins`) only **reports** installed/missing and prints the manual install command; it never modifies your JMeter. |

## Plugin diagnostics

Plugin visibility differs per tool — do not assume uniform coverage:

- `list_plugins` probes **every** plugin in the registry (`jpgc-tst`,
  `jpgc-casutg`, `bzm-parallel`, `jpgc-dummy`) and reports
  `available` / `missing` / `unknown` with the install command.
- `jmeter_info` currently probes **only `jpgc-tst`** in its `plugins` field.
- `analyze_jmeter_log` scans `jmeter.log` for
  `CannotResolveClassException`, `ClassNotFoundException`,
  `NoClassDefFoundError` and maps them to registry requirements — but it
  only produces `pluginDiagnostics` when the log mentions the TST class,
  and only diagnoses `jpgc-tst` today.
- `validate_test_plan`/`run_test` refuse **before invoking the JVM** for
  *any* registry plugin the JMX requires, but only when the state is
  certainly `missing`.

`unknown` means unprovable (classpath outside inspection range, class
present in multiple archives…) — never treated as `missing` and never
blocks execution.

How probing works: it looks up the exact class entry inside the JARs the
standard JMeter launcher actually loads (`lib`, `lib/ext`, `lib/junit`, then
the configured run classpath) — it does not guess versioned JAR names.
Standard JARs must use the lowercase `.jar` suffix like the 5.6.3 launcher;
loose classes and `.zip` files in standard dirs are not counted as loaded.
`bzm-parallel` depends on `jmeter-plugins-cmn-jmeter` (the `kg.apc` package)
— `PluginsManagerCMD install` pulls dependencies automatically; when copying
jars manually into `lib/ext`, copy both.
