#!/usr/bin/env python3
"""Eval harness: natural-language prompt -> model -> prepare_test_plan ->
real MCP server -> JMX, scored against tests/prepare_eval/cases.json.

The harness fetches the REAL tool schema and server instructions via MCP
initialize + tools/list — it does not hand-write the schema. Two LLM modes:

  --llm-mode tools   native tool calling: the real inputSchema is passed as
                     an OpenAI function tool, tool_choice forced (closest to
                     a real MCP client).
  --llm-mode json    system prompt = real instructions + real schema JSON;
                     model must answer with a bare JSON arguments object.

Clarification: when prepare_test_plan returns ready=false with questions,
the questions are fed back (up to --rounds) so completion-after-retry is
measured separately from first-try accuracy.

Modes:
  --oracle   Feed canonical args from cases.json straight into the real MCP
             server (no LLM). Verifies wiring end-to-end.
  (default)  Live model eval; needs EVAL_LLM_BASE_URL/API_KEY/MODEL.

Env (live mode):
  EVAL_LLM_BASE_URL  OpenAI-compatible base URL         (required)
  EVAL_LLM_API_KEY   bearer token                       (required)
  EVAL_LLM_MODEL     model name                         (required)
  EVAL_LLM_EXTRA     optional JSON object merged into request bodies

Usage:
  python run_eval.py --oracle
  python run_eval.py --model gpt-4o-mini --llm-mode tools --lang en
  python run_eval.py --case closed-basic-en --verbose
"""

import argparse
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DEFAULT_CASES = ROOT / "tests" / "prepare_eval" / "cases.json"
TOOL_NAME = "prepare_test_plan"


def load_cases(only=None, corpus=None):
    doc = json.loads(Path(corpus or DEFAULT_CASES).read_text(
        encoding="utf-8"))
    cases = doc["cases"]
    if only:
        cases = [c for c in cases if c["id"] in only]
        if not cases:
            sys.exit(f"no cases matched: {only}")
    return cases


def sha256_text(s):
    return hashlib.sha256(s.encode("utf-8")).hexdigest()


def sha256_file(p):
    return hashlib.sha256(Path(p).read_bytes()).hexdigest()


class MCPClient:
    """Minimal newline-delimited JSON-RPC client for the stdio MCP server."""

    def __init__(self, cmd, env, timeout=60):
        self.proc = subprocess.Popen(
            cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, env=env, text=True,
            encoding="utf-8", errors="replace", bufsize=1)
        self.timeout = timeout
        self._id = 0
        self.instructions = ""
        resp = self.request("initialize", {
            "protocolVersion": "2024-11-05",
            "capabilities": {},
            "clientInfo": {"name": "prepare-eval", "version": "0"}})
        result = resp.get("result", {})
        self.instructions = result.get("instructions", "") or ""
        self._notify("notifications/initialized", {})

    def _send(self, method, params):
        self._id += 1
        msg = {"jsonrpc": "2.0", "id": self._id, "method": method,
               "params": params}
        self.proc.stdin.write(json.dumps(msg) + "\n")
        self.proc.stdin.flush()
        return self._id

    def _notify(self, method, params):
        self.proc.stdin.write(json.dumps(
            {"jsonrpc": "2.0", "method": method, "params": params}) + "\n")
        self.proc.stdin.flush()

    def _read_response(self, want_id):
        deadline = time.time() + self.timeout
        while time.time() < deadline:
            line = self.proc.stdout.readline()
            if not line:
                raise RuntimeError("server closed stdout")
            try:
                msg = json.loads(line)
            except json.JSONDecodeError:
                continue
            if msg.get("id") == want_id:
                return msg
        raise TimeoutError(f"no response for id={want_id}")

    def request(self, method, params):
        rid = self._send(method, params)
        return self._read_response(rid)

    def list_tools(self):
        resp = self.request("tools/list", {})
        return resp.get("result", {}).get("tools", [])

    def call(self, tool, arguments):
        resp = self.request("tools/call",
                            {"name": tool, "arguments": arguments})
        if "error" in resp:
            return {"ok": False, "error": resp["error"]}
        result = resp.get("result", {})
        content = result.get("content", [])
        for item in content:
            if item.get("type") == "text":
                try:
                    return json.loads(item["text"])
                except json.JSONDecodeError:
                    return {"ok": False, "raw": item["text"]}
        return result

    def close(self):
        try:
            self.proc.stdin.close()
        except Exception:
            pass
        try:
            self.proc.wait(timeout=5)
        except Exception:
            self.proc.kill()


def build_server(workdir):
    bindir = Path(tempfile.mkdtemp(prefix="prepare-eval-bin-"))
    exe = bindir / ("mcp-jmeter.exe" if os.name == "nt" else "mcp-jmeter")
    subprocess.run(["go", "build", "-o", str(exe), "./cmd/mcp-jmeter"],
                   cwd=ROOT, check=True)
    env = dict(os.environ)
    env["JMETER_MCP_WORKDIR"] = workdir
    env["JMETER_MCP_MAX_THREADS"] = ""
    env["JMETER_MCP_ALLOWED_HOSTS"] = ""
    return [str(exe)], env


class LLM:
    """OpenAI-compatible chat client with retry/backoff."""

    def __init__(self, base_url, api_key, model):
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.model = model

    def chat(self, messages, tools=None, tool_choice=None):
        body = {"model": self.model, "messages": messages,
                "temperature": 0}
        if tools:
            body["tools"] = tools
            body["tool_choice"] = tool_choice or "auto"
        else:
            body["response_format"] = {"type": "json_object"}
        extra = os.environ.get("EVAL_LLM_EXTRA")
        if extra:
            body.update(json.loads(extra))
        req = urllib.request.Request(
            self.base_url + "/chat/completions",
            data=json.dumps(body).encode(),
            headers={"Content-Type": "application/json",
                     "Authorization": f"Bearer {self.api_key}"})
        last_err = None
        for attempt in range(6):
            try:
                with urllib.request.urlopen(req, timeout=180) as resp:
                    return json.loads(resp.read())
            except urllib.error.HTTPError as e:
                last_err = e
                if e.code not in (429, 500, 502, 503, 504):
                    raise
                retry_after = e.headers.get("Retry-After")
                delay = float(retry_after) if retry_after else \
                    min(2 ** attempt * 5, 60)
                time.sleep(delay + attempt)
            except (urllib.error.URLError, TimeoutError) as e:
                last_err = e
                time.sleep(min(2 ** attempt * 5, 60))
        raise last_err


def extract_json_args(text):
    text = text.strip()
    if text.startswith("```"):
        text = text.split("\n", 1)[1].rsplit("```", 1)[0].strip()
    # Tolerate prose around the JSON object.
    start, end = text.find("{"), text.rfind("}")
    if start == -1 or end <= start:
        raise ValueError(f"no JSON object in model output: {text[:200]}")
    return json.loads(text[start:end + 1])


def tool_spec(tool):
    return {"type": "function",
            "function": {"name": tool.get("name", TOOL_NAME),
                         "description": tool.get("description", ""),
                         "parameters": tool.get("inputSchema", {})}}


PRESERVE_RULE = (
    "Preserve every constraint the user states, even conflicting ones; "
    "the server validates and asks questions. Never drop a stated "
    "requirement silently, and never set allow_state_changing_requests "
    "unless the user explicitly asked for it.")


def llm_propose(LLMCls, mode, instructions, schema_tool, prompt,
                history=None):
    """One LLM turn -> (arguments dict, raw text)."""
    if mode == "tools":
        system = (instructions or
                  "You are an MCP client. Call the requested tool.")
        system += chr(10)*2 + PRESERVE_RULE
        messages = [
            {"role": "system", "content": system},
            {"role": "user", "content": prompt},
        ]
        for h in history or []:
            messages.append({"role": "user", "content": h})
        data = LLMCls.chat(messages, tools=[tool_spec(schema_tool)],
                           tool_choice={"type": "function",
                                        "function": {"name": TOOL_NAME}})
        msg = data["choices"][0]["message"]
        for tc in msg.get("tool_calls") or []:
            fn = tc.get("function", {})
            if fn.get("name") == TOOL_NAME:
                return json.loads(fn["arguments"]), fn["arguments"]
        # fallback: content may hold JSON
        return extract_json_args(msg.get("content") or ""), \
            msg.get("content") or ""
    # json mode
    schema_json = json.dumps(schema_tool.get("inputSchema", {}),
                             ensure_ascii=False, indent=2)
    system = (
        (instructions + "\n\n" if instructions else "") +
        f"Convert the user's request into arguments for the MCP tool "
        f"{TOOL_NAME}. Its input schema is:\n{schema_json}\n\n"
        "Respond with ONLY the JSON arguments object — no prose, no "
        "markdown. " + PRESERVE_RULE)
    messages = [{"role": "system", "content": system},
                {"role": "user", "content": prompt}]
    for h in history or []:
        messages.append({"role": "user", "content": h})
    data = LLMCls.chat(messages)
    text = data["choices"][0]["message"]["content"]
    return extract_json_args(text), text


def check_request_expect(jmx_path, expects):
    """Parse JMX XML; for each {method,path,expected_status} require ONE
    HTTPSamplerProxy carrying method+path, plus a response_code
    ResponseAssertion inside that sampler's own hashTree holding the
    status pattern. Returns a list of failure strings."""
    import xml.etree.ElementTree as ET
    if not expects:
        return []
    try:
        root = ET.parse(jmx_path).getroot()
    except Exception as e:
        return [f"cannot parse JMX {jmx_path}: {e}"]

    def direct_props(elem):
        out = {}
        for ch in elem:
            if ch.tag in ("stringProp", "boolProp", "intProp",
                          "longProp", "floatProp", "doubleProp"):
                if ch.get("name"):
                    out[ch.get("name")] = (ch.text or "").strip()
        return out

    samplers = []
    for parent in root.iter():
        kids = list(parent)
        for idx, ch in enumerate(kids):
            if ch.tag != "HTTPSamplerProxy":
                continue
            assertions = []
            if idx + 1 < len(kids) and kids[idx + 1].tag == "hashTree":
                for a in kids[idx + 1].iter("ResponseAssertion"):
                    assertions.append(a)
            samplers.append((direct_props(ch), assertions))

    fails = []
    for i, re_ in enumerate(expects):
        method = re_.get("method")
        path = re_.get("path")
        status = re_.get("expected_status")
        if isinstance(status, float) and status.is_integer():
            status = int(status)
        hit = None
        for props, assertions in samplers:
            if method and props.get("HTTPSampler.method") != method:
                continue
            if path is not None and                     props.get("HTTPSampler.path") != path:
                continue
            hit = (props, assertions)
            break
        if hit is None:
            fails.append(f"[{i}] no sampler method={method} path={path}")
            continue
        props, assertions = hit
        if status is None:
            continue
        ok = False
        for a in assertions:
            ap = direct_props(a)
            if ap.get("Assertion.test_field") != "Assertion.response_code":
                continue
            texts = [(t.text or "").strip()
                     for t in a.iter("stringProp") if t.text]
            if str(status) in texts:
                ok = True
                break
        if not ok:
            fails.append(f"[{i}] sampler path={props.get('HTTPSampler.path')} "
                         f"lacks response_code assertion = {status}")
    return fails


def check(case, out, jmx_text):
    """Expectation checker — mirrors tests/prepare_eval_test.go."""
    exp = case["expect"]
    fails = []

    def fail(msg):
        fails.append(msg)

    want_ok = exp.get("ok", True)
    if out.get("ok") != want_ok:
        fail(f"ok={out.get('ok')} want {want_ok}: {str(out)[:200]}")
    if want_ok and "ready" in exp and out.get("ready") != exp["ready"]:
        fail(f"ready={out.get('ready')} want {exp['ready']}")

    norm = out.get("normalized_plan") or {}
    for k, want in (exp.get("normalized") or {}).items():
        if norm.get(k) != want:
            fail(f"normalized_plan.{k}={norm.get(k)!r} want {want!r}")

    codes = {c.get("code") for c in out.get("conflicts") or []}
    for code in exp.get("codes") or []:
        if code not in codes:
            fail(f"missing conflict code {code} (have {sorted(codes)})")

    missing = {m.get("field") for m in out.get("missing") or []}
    for f in exp.get("missing_fields") or []:
        if f not in missing:
            fail(f"missing field {f} (have {sorted(missing)})")

    warnings = "\n".join(out.get("warnings") or [])
    for w in exp.get("warnings_contain") or []:
        if w not in warnings:
            fail(f"warnings missing {w!r}")

    plugins = set(out.get("requiredPlugins") or [])
    for p in exp.get("required_plugins_has") or []:
        if p not in plugins:
            fail(f"requiredPlugins missing {p} (have {sorted(plugins)})")
    for p in exp.get("required_plugins_lacks") or []:
        if p in plugins:
            fail(f"requiredPlugins must not contain {p}")

    # next-step argument VALUES (not just presence).
    next_args = ((out.get("next") or {}).get("arguments")) or {}
    for k, want in (exp.get("next_args_values") or {}).items():
        if next_args.get(k) != want:
            fail(f"next.arguments.{k}={next_args.get(k)!r} want {want!r}")

    jmx_path = out.get("jmx_file")
    jmx_text = None
    if not exp.get("no_jmx") and jmx_path:
        try:
            jmx_text = Path(jmx_path).read_text(encoding="utf-8",
                                                errors="replace")
        except OSError as e:
            fail(f"cannot read JMX {jmx_path}: {e}")
    if exp.get("no_jmx"):
        if jmx_path:
            fail(f"expected no JMX, got {jmx_path}")
    else:
        if not jmx_path:
            fail("ready but no jmx_file")
        elif jmx_text is not None:
            for s in exp.get("jmx_contains") or []:
                if s not in jmx_text:
                    fail(f"JMX missing {s!r}")
            any_groups = exp.get("jmx_contains_any") or []
            if any_groups and jmx_text is not None and not any(
                    all(s in jmx_text for s in g) for g in any_groups):
                fail(f"JMX matches no jmx_contains_any group: {any_groups}")
            for s in exp.get("jmx_lacks") or []:
                if s in jmx_text:
                    fail(f"JMX must not contain {s!r}")
            # request_expect: value-level checks bound to the SAME
            # sampler element (method+path) and its own assertions —
            # substring matching could mix values across requests.
            for i, f_ in enumerate(check_request_expect(jmx_path,
                                                        exp.get(
                                                            "request_expect"))):
                fail(f"request_expect[{i}]: {f_}")

    if exp.get("next_tool"):
        nxt = out.get("next") or {}
        if nxt.get("tool") != exp["next_tool"]:
            fail(f"next.tool={nxt.get('tool')!r}")
        args = nxt.get("arguments") or {}
        for k in exp.get("next_args_has") or []:
            if k not in args:
                fail(f"next.arguments missing {k}")

    return fails


def git_rev():
    try:
        return subprocess.run(
            ["git", "rev-parse", "HEAD"], cwd=ROOT,
            capture_output=True, text=True, timeout=10
        ).stdout.strip() or None
    except Exception:
        return None


def main():
    try:
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")
    except Exception:
        pass
    ap = argparse.ArgumentParser()
    ap.add_argument("--oracle", action="store_true",
                    help="feed canonical args, no LLM")
    ap.add_argument("--model", default=os.environ.get("EVAL_LLM_MODEL"))
    ap.add_argument("--base-url",
                    default=os.environ.get("EVAL_LLM_BASE_URL"))
    ap.add_argument("--api-key", default=os.environ.get("EVAL_LLM_API_KEY"))
    ap.add_argument("--llm-mode", choices=["tools", "json"], default="tools")
    ap.add_argument("--rounds", type=int, default=2,
                    help="clarification rounds after ready=false")
    ap.add_argument("--corpus", default=None,
                    help="cases JSON file (default tests/prepare_eval/"
                         "cases.json)")
    ap.add_argument("--case", action="append", dest="cases")
    ap.add_argument("--lang", choices=["en", "vi"], default="en")
    ap.add_argument("--out", default=str(
        ROOT / "benchmarks" / "prepare-eval" / "results"))
    ap.add_argument("--verbose", action="store_true")
    args = ap.parse_args()

    cases = load_cases(args.cases, args.corpus)
    skipped = []
    if not args.oracle:
        kept = []
        for c in cases:
            if c.get("live") is False:
                skipped.append(c["id"])
            else:
                kept.append(c)
        cases = kept
        if skipped:
            print(f"skipping oracle-only cases: {', '.join(skipped)}")

    workdir = tempfile.mkdtemp(prefix="prepare-eval-work-")
    cmd, env = build_server(workdir)
    client = MCPClient(cmd, env)
    tools = client.list_tools()
    schema_tool = next((t for t in tools if t.get("name") == TOOL_NAME),
                       {"name": TOOL_NAME, "inputSchema": {}})
    if not args.oracle and not any(
            t.get("name") == TOOL_NAME for t in tools):
        sys.exit(f"{TOOL_NAME} not found in tools/list")

    llm = None
    if not args.oracle:
        if not (args.model and args.base_url and args.api_key):
            sys.exit("live mode needs --model/--base-url/--api-key "
                     "(or EVAL_LLM_MODEL/BASE_URL/API_KEY)")
        llm = LLM(args.base_url, args.api_key, args.model)

    # Provenance: identical runs must share corpus+schema+prompt hashes.
    prompt_template = {
        "llm_mode": args.llm_mode,
        "instructions_sha256": sha256_text(client.instructions),
        "input_schema_sha256": sha256_text(json.dumps(
            schema_tool.get("inputSchema", {}), sort_keys=True)),
        "tool_description_sha256": sha256_text(
            schema_tool.get("description", "")),
        "clarification_instruction":
            "questions fed back, up to " + str(args.rounds) + " rounds",
        "preserve_constraints_rule": PRESERVE_RULE,
    }
    provenance = {
        "cases_sha256": sha256_file(args.corpus or DEFAULT_CASES),
        "harness_sha256": sha256_file(__file__),
        "git_rev": git_rev(),
        "prompt_template": prompt_template,
    }

    results = []
    first_try_pass = pass_after_feedback = 0
    try:
        for case in cases:
            prompt = case.get(f"prompt_{args.lang}") or case.get("prompt")
            rec = {"id": case["id"], "prompt": prompt, "lang": args.lang,
                   "attempts": []}
            t0 = time.time()
            try:
                if args.oracle:
                    tool_args = case["args"]
                    rec["model_args"] = tool_args
                    out = client.call(TOOL_NAME, tool_args)
                    fails = check(case, out, None)
                    rec["attempts"].append({"round": 0, "ready":
                                            out.get("ready"),
                                            "failures": fails})
                else:
                    history = []
                    fails = None
                    for rnd in range(args.rounds + 1):
                        tool_args, raw = llm_propose(
                            llm, args.llm_mode, client.instructions,
                            schema_tool, prompt, history)
                        rec.setdefault("model_args", tool_args)
                        rec.setdefault("model_raw", raw)
                        out = client.call(TOOL_NAME, tool_args)
                        fails = check(case, out, None)
                        rec["attempts"].append({
                            "round": rnd,
                            "ready": out.get("ready"),
                            "args": tool_args,
                            "failures": fails,
                            "questions": out.get("questions") or
                            [m.get("fix") for m in
                             (out.get("missing") or [])] +
                            [c.get("fix") for c in
                             (out.get("conflicts") or [])],
                        })
                        # Only a ready=false result has real questions to
                        # feed back. A ready=true plan is final — expectation
                        # mismatches are scored, not retried (retrying would
                        # also collide on the same file_name).
                        if not fails or out.get("ready") or rnd == args.rounds:
                            break
                        qs = out.get("questions") or []
                        if not qs:
                            qs = [f.get("reason") for f in
                                  (out.get("missing") or []) +
                                  (out.get("conflicts") or [])
                                  if isinstance(f, dict)]
                        history.append(
                            "The tool returned ready=false. Server "
                            "questions: " + json.dumps(qs, ensure_ascii=False)
                            + ". Answer using ONLY information present in "
                            "the original request; if something is truly "
                            "unspecified, omit it and let the server ask "
                            "again — do not invent values or drop stated "
                            "constraints.")
                    rec["mcp_result"] = {
                        k: out.get(k) for k in
                        ("ok", "ready", "jmx_file", "conflicts", "missing",
                         "warnings", "requiredPlugins", "next")}
            except Exception as e:
                fails = [f"harness error: {e}"]
                rec["attempts"].append({"round": -1,
                                        "failures": fails})
                out = {}
            rec["elapsed_sec"] = round(time.time() - t0, 2)
            # first_try = round 0 outcome; final = last attempt outcome.
            att = rec["attempts"]
            rec["first_try_pass"] = bool(att) and not att[0]["failures"]
            rec["pass_after_feedback"] = bool(att) and not att[-1]["failures"]
            rec["failures"] = att[-1]["failures"] if att else ["no attempts"]
            rec["pass"] = rec["pass_after_feedback"]
            first_try_pass += rec["first_try_pass"]
            pass_after_feedback += rec["pass_after_feedback"]
            results.append(rec)
            mark = "PASS" if rec["pass"] else "FAIL"
            extra = "" if rec["first_try_pass"] == rec["pass_after_feedback"] else \
                f" (first_try={'PASS' if rec['first_try_pass'] else 'FAIL'})"
            print(f"[{mark}{extra}] {case['id']} ({rec['elapsed_sec']}s)")
            if args.verbose or not rec["pass"]:
                for f in rec["failures"]:
                    print(f"       - {f}")
                if not args.oracle:
                    for a in rec["attempts"]:
                        print(f"       round{a['round']}: ready="
                              f"{a.get('ready')} args="
                              f"{json.dumps(a.get('args', {}), ensure_ascii=False)[:300]}")
            if not args.oracle:
                time.sleep(1.5)
    finally:
        client.close()

    outdir = Path(args.out)
    outdir.mkdir(parents=True, exist_ok=True)
    stamp = time.strftime("%Y%m%d-%H%M%S")
    mode = ("oracle" if args.oracle
            else f"{args.model}-{args.llm_mode}") + f"-{args.lang}"
    path = outdir / f"eval-{mode}-{stamp}.json"
    n = len(cases)
    path.write_text(json.dumps({
        "mode": mode, "model": args.model, "llm_mode": args.llm_mode,
        "lang": args.lang, "rounds": args.rounds,
        "cases": n, "skipped_oracle_only": skipped,
        "first_try_pass": first_try_pass, "pass_after_feedback": pass_after_feedback,
        "provenance": provenance, "results": results},
        indent=2, ensure_ascii=False), encoding="utf-8")
    print(f"\nfirst-try {first_try_pass}/{n}, final {pass_after_feedback}/{n} "
          f"-> {path}")
    sys.exit(0 if pass_after_feedback == n else 1)


if __name__ == "__main__":
    main()
