package server

// Instructions — text sent to the client in the MCP initialize response
// (server instructions per the spec). Deliberately short: every byte here is
// re-sent in every client request. Tools still return JSON with "ok"/"error".
const Instructions = `MCP server for Apache JMeter (non-GUI). Tools return JSON with "ok"; errors are in "error".

WORKFLOW:
1. jmeter_info — check JMeter/workdir.
2. prepare_test_plan — preferred entry point: short schema
   (name/target/workload/acceptance) → validated .jmx + next-step args for
   run_test_suite. If ready=false, ask the returned questions and correct the
   indicated fields; do not run. When ready=true, use next.arguments.
   Use import_test_plan for cURL, OpenAPI/Swagger, or HAR sources, and
   create_test_plan only for advanced parameters.
3. run_test_suite — validate (1 thread/1 loop) → run → analyze → check SLO
   in one call. Pass thresholds max_p95_ms/max_error_pct/min_throughput_per_sec.
   Compact by default: verdict, jtl, metrics, slo. detail=true for stage output.
   Only use run_test/validate_test_plan/analyze_results/check_slo separately when debugging.
4. submit_test/get_status/cancel_test when an async coordinator is available.

PLANNER LOAD MODEL (workload):
- closed: users/ramp_sec + duration_sec or loops; smoke supplies small defaults.
- open: rps/ramp_sec/duration_sec. rps means journey starts/second; multiple
  requests per journey increase total HTTP RPS. Core JMeter needs no TST plugin.
  open cannot take users — when the user did not name a mode, a stated user
  count plus a per-second goal is closed + target_rps (rps_basis 'requests'
  or 'journeys' matching the goal's unit). If the user explicitly asks for
  the open model, still pass users + rps and let the server ask.
- concurrency: users/ramp_sec/steps/hold_sec; jpgc-casutg required.
- mixed: journeys[] each with name, requests and workload.
Do not guess a missing target, load, duration or SLO. Read assumptions/warnings.

PRESERVE INTENT:
- Keep every stated constraint, including unsupported or conflicting ones.
  Fixed users plus a throughput goal is workload.mode=closed with
  workload.target_rps (+ rps_basis requests|journeys) — a shaping target,
  not a guarantee. Only pass workload.rps with mode=open; combining
  workload.users with workload.rps in open mode asks for clarification.
- Preserve stated think time even for open mode; do not silently omit it.
- A conflict is a question for the user. Never resolve one by removing a
  stated requirement or inventing a value unless the user supplies the choice.
- Set allow_state_changing_requests=true only when the user explicitly
  authorizes state-changing smoke validation. A POST in the plan alone does
  not authorize the additional validation request.

PLUGINS: requiredPlugins in create_test_plan; stop when a plugin is missing and
install it with PluginsManagerCMD. list_plugins checks the registry.

SAFETY: files only inside JMETER_MCP_WORKDIR; hosts outside
JMETER_MCP_ALLOWED_HOSTS are blocked; never embed credentials in the JMX.
`
