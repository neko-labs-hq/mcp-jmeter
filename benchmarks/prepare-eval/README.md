# prepare-eval — NL → tool arguments → JMX evaluation

Measures the part unit tests cannot: whether a (weak) model turns a natural
language request into correct `prepare_test_plan` arguments, and whether the
server then produces the expected plan/JMX.

## Layers

| Layer | What it proves | Where |
|---|---|---|
| Oracle args → server | normalization, validation, JMX, plugins, next-step | `tests/prepare_eval/cases.json` + `tests/prepare_eval_test.go` (deterministic, runs in `go test ./tests`) |
| Live model → args → server | model's schema adherence and intent extraction | `run_eval.py` (opt-in, needs an LLM API key) |

`cases.json` is the shared corpus: each case has an English `prompt`, a
Vietnamese `prompt_vi`, the canonical `args` a correct model should emit,
and an `expect` block — ready flag, normalized plan **values**, conflict
codes, missing fields, JMX substrings **and request-level values**
(`request_expect`: method/path/expected_status inside the generated JMX),
plugin requirements, warnings, and `next_args_values` for forwarded SLO
thresholds. Cases with `"live": false` are oracle-only: their canonical
args are intentionally invalid inputs no reasonable model would produce
from the prompt; they still run in the Go test and `--oracle` mode.

## Oracle mode (no LLM needed)

```sh
python benchmarks/prepare-eval/run_eval.py --oracle
```

Builds `cmd/mcp-jmeter`, spawns it over stdio MCP, fetches the real
`initialize` instructions and `tools/list` schema, feeds the canonical
args for every case, and applies the same expectation checks as the Go
test. This validates the corpus and the MCP wiring end-to-end.

## Live mode (model evaluation)

```sh
EVAL_LLM_BASE_URL=https://api.openai.com/v1 \
EVAL_LLM_API_KEY=sk-... \
EVAL_LLM_MODEL=<model-name> \
python benchmarks/prepare-eval/run_eval.py --llm-mode tools --lang en
```

The harness does **not** hand-write the tool schema. It reads the real
`inputSchema` and server `instructions` from the running MCP server:

- `--llm-mode tools` (default): passes the real schema as an OpenAI
  function tool with forced `tool_choice` — closest to a real MCP client.
- `--llm-mode json`: system prompt = real instructions + real schema JSON;
  the model must answer with a bare JSON arguments object.

Both modes append the same `PRESERVE_RULE` to the system message: keep every
stated constraint (even conflicting ones), never drop a requirement
silently, and never set `allow_state_changing_requests` unless the user
explicitly asked.

When `prepare_test_plan` returns `ready=false` with questions, the questions
are fed back (up to `--rounds`, default 2) so completion-after-clarification
is measured separately from first-try accuracy. A `ready=true` result is
final — expectation mismatches are scored, never retried.

Options: `--case <id>` (repeatable), `--lang en|vi`, `--llm-mode`,
`--rounds`, `--verbose`, `--out <dir>`. `EVAL_LLM_EXTRA` accepts a JSON
object merged into the chat request body.

## Scoring

Two numbers per run, reported separately:

- **first-try pass rate** — expectations met on the first tool call.
- **pass_after_feedback** — expectations met after clarification rounds.
  Note this includes cases that pass by correctly returning `ready=false`
  (e.g. asking for missing information); it is not the same as completing
  a runnable scenario.

A case passes only if **every** expectation holds — a model that emits
valid arguments but picks the wrong mode, invents a missing duration,
drops a stated constraint (e.g. think time, a second load dimension), or
silently sets `allow_state_changing_requests` fails.

`peak-threads-cap` assumes the default `JMETER_MCP_MAX_THREADS` (500); the
runner clears the env var for the server process.

`request_expect` is checked by parsing the JMX: method, path and
`expected_status` must belong to the SAME `HTTPSamplerProxy` and its own
`ResponseAssertion` — values cannot leak across requests.

Product note: a model emitting `allow_state_changing_requests: true` only
proves it sent a boolean — it does not prove the user consented. Whether
that flag may be set should be enforced by operator/client policy, not by
the model. The eval never executes state-changing requests.

## Provenance

Every results file records `provenance`: sha256 of `cases.json`, sha256 of
the real `instructions` and `inputSchema` served by the server under test,
the prompt template hash, model name, `--llm-mode`, `--lang`, `--rounds`,
and the git revision. Only compare runs with identical provenance.

Live-mode results depend on the model and prompt phrasing; run both
`--lang en` and `--lang vi` before drawing conclusions. Report pass rate
per mode (closed/open/concurrency/mixed/smoke) as well as overall.

## Evaluating live models

Live runs depend on the chosen model, tool-calling implementation, and prompt phrasing; run both `--lang en` and `--lang vi` before drawing conclusions, and inspect per-mode pass rates (`closed`, `open`, `concurrency`, `mixed`, `smoke`) alongside overall scores.

When comparing runs or tracking regressions, verify that `provenance` hashes (`cases_sha256`, `input_schema_sha256`, `instructions_sha256`) match. Output transcripts can be written to a local directory with `--out <dir>` (JSON result files are gitignored).

Common failure modes tracked as regression cases in `cases.json`:

- **Invented values**: emitting a default `duration_sec` when the prompt omitted duration instead of returning `ready: false` (`missing-duration`).
- **Ambiguous status expectations**: emitting composite values like `"101 or 200"` in `expected_status` (now rejected server-side with `INVALID_VALUE` by `expectedStatusCode` in `internal/server/prepare.go`, locked by `TestPrepareExpectedStatusValidation` and oracle-only cases `bad-expected-status-*`).
- **Conflicting users + RPS**: dropping one constraint instead of asking or mapping to `closed` + `target_rps` (`users-and-rps-variant-*`).
- **Holdout corpus**: `cases_holdout.json` contains 8 unseen prompts per language kept separate from schema/instruction tuning.
