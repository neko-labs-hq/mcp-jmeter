# Design decisions and JMeter runtime notes

Deep technical decisions: the percentile algorithm, JVM heap, differences
from reference implementations, and why assertions are mandatory.

## Four design points worth explaining

**1. Percentiles are computed exactly like JMeter, not like numpy.**
JMeter uses `commons-math3` `Percentile` with estimation type `LEGACY`:

```
pos = p/100 * (n+1)
pos < 1   -> min
pos >= n  -> max
else      -> linear interpolation between sorted[⌊pos⌋-1] and sorted[⌊pos⌋]
```

This is why JMeter's p95 and k6's p95 differ by a few ms on **the same
dataset** — the two tools use different formulas; neither is "wrong". The
valid domain is `(0, 100]`; `p=0` is rejected (commons-math3 also throws
`OutOfRangeException`).

**2. No tool launches the GUI.**
The GUI is for authoring tests, not measuring. A reference implementation had
an `execute_jmeter_test` tool launching the GUI via `Popen` — an agent calling
it on a headless CI machine would hang until timeout.

**3. `calcMode` of the Constant Throughput Timer is written by name, not by
number.**
A wrong ordinal is a silent error: the test still runs, still produces
numbers, but off by a thread-count factor.

| Ordinal | Name |
|---|---|
| 0 | this thread only |
| 1 | all active threads |
| 2 | all active threads in current thread group |
| 3 | all active threads (shared) |
| 4 | all active threads in current thread group (shared) |

The package default is `all active threads (shared)` — the only mode where
the number you enter is the true total throughput of the whole test. Under
`this thread only`, 600/min with 10 threads yields 6000/min.

**4. Samplers always have timeouts, defaulting to 5000 / 30000 ms.**
JMeter leaves these fields empty for **infinite** waits — same as upstream,
and the worst possible default for measurement. The consequence is not
"the test errors" but **silently wrong numbers**: a hung connection pins that
thread forever, a pinned thread produces no samples, so it **disappears from
the statistics** instead of counting as slow. p95 stays pretty while the
server has stopped responding.

The package uses exactly the two numbers JMeter ships in
`bin/templates/build-web-test-plan.jmx` (`5000` / `30000`) as defaults.
Infinite requires an explicit `null`. Settable at plan level and overridable
per request.

`follow_redirects` and `auto_redirects` are **mutually exclusive** (in the GUI
they are two radio buttons in one group); enabling both is rejected rather
than silently choosing for you.

## JMeter heap (`heap_mb`)

The launcher defaults to `-Xms1g -Xmx1g` and only sets it **when `HEAP` is
unset**, so `run_test`/`build_html_report` can override via env — no need to
edit `jmeter.bat`.

Two reasons to raise it:

- `-e`/`-g` load the **entire** JTL into heap to compute percentiles and draw
  charts. A multi-hundred-MB JTL dies with `OutOfMemoryError` mid-report —
  the test finished, the data is intact, but the report is lost.
- Many threads + long tests fill the 1 GB heap; the JVM GCs constantly and
  **the measurements reflect JMeter itself, not the system under test**. This
  is the heap of the LOAD GENERATOR, not of the target server.

`-Xms` equals `-Xmx`: a heap that grows mid-run also triggers extra GC and
noises the measurements. Allowed range 128..65536 MB; setting more than
physical RAM prevents JVM startup.

## Why assertions are mandatory, not optional

The JTL `success` column **only reflects HTTP status**. An API returning
`200 OK` with body `{"error":"out of stock"}` counts as SUCCESS. Then:

- `errorPct` reports `0.00%` while 100% of business transactions fail;
- measured p95 is the p95 of **error responses** — usually faster than real
  responses, so the report looks better than reality.

This is not speculation. A real run on JMeter 5.6.3 with a
`create_test_plan`-generated plan produced this sampler in the `.jtl`:

```xml
<httpSample t="2" ts="..." s="false" lb="ShouldFail" rc="200" rm="OK">
  <assertionResult>
    <name>A_fail_body</name>
    <failure>true</failure>
    <failureMessage>Test failed: text expected to contain /THIS_STRING_IS_ABSENT/</failureMessage>
  </assertionResult>
</httpSample>
```

`rc="200" rm="OK"` but `s="false"` — the assertion itself turned an HTTP 200
into a failed sample. Without assertions those 4 samples sit in the
"success" column.

That is why `create_test_plan` **always** returns a warning at the top of the
list when the plan has no assertions, and `analyze_test_plan` rates this an
`error`.

Two related traps, both silent:

- `assume_success=true` calls `sampleResult.setSuccessful(true)` **before**
  the assertion evaluates its patterns (verified in `ResponseAssertion`
  bytecode). The assertion still runs and can still record a failure — what
  it does is clear any failure state set earlier (HTTP error status, a
  previous assertion), so an earlier error can be masked while this
  assertion's own result is still evaluated normally.
- In JMeter's source, the pattern-list key is `Asserion.test_strings` —
  **missing one `t`**. This is a real typo present in every JMeter template.
  Writing it correctly as `Assertion.test_strings` makes JMeter read an empty
  list: the assertion exists, reports no error, checks nothing, every sample
  passes. The JMX builder writes the typo (with an explanatory comment);
  `analyze_test_plan` reports `error` if it sees the correctly-spelled
  variant.

## Differences from reference implementations

References (`QAInsights/jmeter-mcp-server`, `canyonlabz/mcp-perf-suite`) were
read only to understand the tool surface. **No code was copied** — that repo
has no LICENSE, so reuse rights do not exist.

Fixes with real consequences:

- `subprocess.run` **has a timeout**. The reference had none: a test with
  `Loop Count = -1` and no Scheduler would hang the agent forever.
- **`shell=False`** everywhere + an allow-list regex for `-J` property names.
- **Directory sandbox**: every path is forced inside `JMETER_MCP_WORKDIR`.
- **Refuses to append to an existing JTL** — JMeter appends and mixes two
  runs' numbers.
- **Reads the real exit code from `jmeter.bat`.** On error the bat jumps to
  the `:pause` label, prints `errorlevel=N`, then calls `pause`; the whole
  file's exit code becomes `pause`'s (= 0). Without handling, every failed
  run reports "success".
- **Normalizes `JMETER_BIN` for the child process.** `jmeter.bat` treats this
  variable as the `bin` *directory* and concatenates directly:
  `-jar "%JMETER_BIN%ApacheJMeter.jar"`. Pointing it at `bin/jmeter.bat`
  yields `jmeter.batApacheJMeter.jar` → `Unable to access jarfile`.
- **`stdin=DEVNULL`** so `pause` does not sit waiting for a keyboard until
  timeout.
- **Metrics computed from JTL directly**, not parsed from JMeter stdout.

## Threat model (summary)

- **The agent is semi-trusted**: every input (file names, hosts, JMX, JTL,
  tool parameters) is treated as untrusted — workdir sandbox, host
  allow-list, fail-closed JMX scan before running.
- **JMeter subprocess is an untrusted-code risk**: JMX can contain JSR223 /
  BeanShell / OS Process samplers → arbitrary code execution in the child
  JVM. Distributed workers block via `internal/jmxpolicy`; local MCP relies
  on `JMETER_MCP_ALLOW_RUN` + allowed hosts + `analyze_test_plan` warnings.
- **JMX/JTL are plaintext**: literal credentials are a permanent leak — never
  commit them, use `${__P(...)}`.
- **Distributed**: workers receive JMX via the artifact store → trust that
  artifacts passed policy; heartbeat/complete must match `attempt`+`leaseToken`
  against replay; the Job Object (Windows) cleans up JVMs when a worker dies —
  POSIX has no equivalent containment; do not deploy unverified Linux
  workers.
- **MCP stdio**: stdout is the protocol — logs go to stderr only; EOF on
  stdin cancels in-flight executions.
