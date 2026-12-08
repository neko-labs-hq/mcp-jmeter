# Verification — where every constant came from

> **Historical note**: this document was written during the Python
> implementation phase (`jmeter_mcp/` — since removed after the Go migration).
> The constants, algorithms, and technical evidence recorded here remain the
> source of truth for the Go implementation; where "Python" is mentioned it
> describes frozen contract behavior (see `docs/api-contract.md` and
> `tests/golden/`).

Principle: no number in this package is a guess. This file records how each
thing was verified, so anyone reading the code can re-check it later.

Verification environment:

- JMeter `5.6.3` (`jmeter -v` banner returns `5.6.3`)
- Second version used for comparison: JMeter `5.5`
- Java `25` (`java version "25" 2025-09-16 LTS`)
- `mcp` `1.26.0` (MIT)

## 1. Percentile algorithm — LEGACY

**Problem**: `numpy.percentile` uses a different formula than JMeter by
default. If computed wrong, every number the MCP returns drifts from
JMeter's own dashboard without anyone noticing.

**Verification method**: read the constant pool of `DescriptiveStatisticsFactory`
inside `ApacheJMeter_core.jar` → estimation type `LEGACY` found. Then compiled
and ran real Java with the `lib/commons-math3-3.6.1.jar` from the 5.6.3
distribution itself.

Real Java output (compared both direct `Percentile` and via
`DescriptiveStatistics`):

```
estimationType=LEGACY
CASE_A p50 legacy=7.5                 descStats=7.5
CASE_A p90 legacy=22.700000000000003  descStats=22.700000000000003
CASE_A p95 legacy=23.0                descStats=23.0
CASE_B p50 legacy=100.0               descStats=100.0
CASE_B p90 legacy=890.0               descStats=890.0
CASE_B p95 legacy=900.0               descStats=900.0
ONE_TO_TEN p5  legacy=1.0    (pos<1  -> min)
ONE_TO_TEN p50 legacy=5.5
ONE_TO_TEN p90 legacy=9.9
ONE_TO_TEN p95 legacy=10.0   (pos>=n -> max)
FOUR p50 legacy=25.0         (interpolation between 20 and 30)
p0 -> OutOfRangeException: out of bounds quantile value: 0, must be in (0, 100]
```

`CASE_A = [1,2,3,5,7,8,10,15,20,23]`, `CASE_B = [10,20,30,50,80,120,200,500,800,900]`.

These numbers live verbatim in the percentile test suite as expected values.
The `(0, 100]` domain is enforced by the implementation with an error.

## 2. `calcMode` of the Constant Throughput Timer

**Problem**: picking the wrong ordinal is a silent error — the test runs
normally, throughput still produces numbers, but off by a thread-count
factor.

**Verification method**: `ConstantThroughputTimerResources.properties` inside
`lib/ext/ApacheJMeter_components.jar` maps `calcMode.1=this thread only`, …;
the constant pool of `ConstantThroughputTimer$Mode.class` contains
`calcMode.1`..`calcMode.5` in exact enum declaration order. Ordinal =
position - 1.

| Ordinal | Name |
|---|---|
| 0 | this thread only |
| 1 | all active threads |
| 2 | all active threads in current thread group |
| 3 | all active threads (shared) |
| 4 | all active threads in current thread group (shared) |

Independently confirmed by `canyonlabz/mcp-perf-suite` (MIT) with the same
mapping.

## 3. `doubleProp` format — verified by behavior, not by reading files

The only thing that **cannot** be verified by reading artifacts: no `.jmx`
in the distribution contains `ConstantThroughputTimer`, so there is no
sample to compare.

**Verification method**: let JMeter answer for itself. Generated two
otherwise-identical test plans differing only in the throughput value, ran
them for real, and measured observed RPS:

```
tpm600 :  target=10.00/s  observed=10.07/s  n=200  19.9s
tpm1200:  target=20.00/s  observed=20.08/s  n=400  19.9s
observed ratio = 1.99  (expected ~2.0)
```

If JMeter ignored the timer element, both runs would have fired at full speed
and produced identical RPS. The 1.99 ratio proves it reads the value inside
`doubleProp`. Script: `.probe/timer_proof.py` (one-off probe, removed with the Python tree; the timer path is now covered by `internal/throughput` tests).

## 4. Numbers match JMeter's HTML dashboard

Ran end-to-end 48 samples then compared `analyze_results` against the
`statistics.json` JMeter itself generated (`-e -o`):

```
label             n     JM p95    MY p95     JM p99    MY p99    JM med   MY med
GET fail         12       2.00      2.00       2.00      2.00      1.00     1.00
Total            48     131.80    131.80     145.00    145.00     15.50    15.50
GET slow         12     145.00    145.00     145.00    145.00     85.50    85.50
GET fast         12      27.00     27.00      27.00     27.00     15.00    15.00
POST create      12      31.00     31.00      31.00     31.00     18.00    18.00

FULL MATCH: True
```

## 5. Other properties, read from the installation

Three different files, not one. Recorded which file so readers fix the right
place — and which lines are commented, because a commented line means that
value is a **code default**, and editing `user.properties` is required for it
to take effect:

| Property | Value | File | Status | Used in |
|---|---|---|---|---|
| `jmeter.reportgenerator.statistic_window` | `20000` | `bin/user.properties:80` | commented | `percentile` — sliding window |
| `jmeter.reportgenerator.overall_granularity` | `60000` | `bin/reportgenerator.properties:81` | enabled | default of `results_over_time` |
| `aggregate_rpt_pct1/2/3` | `90/95/99` | `bin/jmeter.properties:874-878` | commented | `internal/stats.DefaultPercentiles` |
| `sampleresult.timestamp.start` | `true` | `bin/jmeter.properties:584` | enabled | `Sample.end_ms = timestamp + elapsed` |
| `testplan_validation.nb_threads_per_thread_group` | `1` | `bin/jmeter.properties:1315` | commented | only when the GUI calls `RunMode.VALIDATION`; CLI does not use it |
| `testplan_validation.number_iterations` | `1` | `bin/jmeter.properties:1324` | commented | only when the GUI calls `RunMode.VALIDATION`; CLI does not use it |
| `testplan_validation.ignore_timers` | `true` | `bin/jmeter.properties:1321` | commented | only when the GUI calls `RunMode.VALIDATION`; CLI does not use it |

`statistic_window` does **not** exist in `jmeter.properties` — searching there
finds nothing. It appears exactly once in all of `bin/`, in `user.properties`
line 80, as a comment.

The three `testplan_validation.*` properties also do not turn `jmeter -n`
into validation mode. JMeter only reads them after the GUI explicitly sets
`RunMode.VALIDATION`; therefore the MCP does not pass `-Jtestplan_validation.*`
and assume load was bounded. The safe CLI approach is verified separately in
section 13.

Default JTL columns (from `jmeter.save.saveservice.*`, cross-checked with a
real JTL produced by a run):

```
timeStamp, elapsed, label, responseCode, responseMessage, threadName, dataType,
success, failureMessage, bytes, sentBytes, grpThreads, allThreads, URL, Latency,
IdleTime, Connect
```

Timer property names, from `lib/ext/ApacheJMeter_components.jar` and
`bin/templates/ThinkTime.jmx`:

- `ConstantTimer.delay`
- `RandomTimer.range`
- `UniformRandomTimer` and `GaussianRandomTimer` **both** reuse the
  `ConstantTimer.delay` key for the offset part
- `SyncTimer` → `groupSize` (0 = all threads of the group) + `timeoutInMs`
- `PreciseThroughputTimer` → `throughput`, `throughputPeriod`, `duration`,
  `batchSize`, `batchThreadDelay`, `randomSeed`

## 6. Assertions: measured evidence, not promises

Why assertions are mandatory cannot be proven by reading documentation. It
was proven by a real run: generated a JMX with 4 samplers and 4 assertion
types, fired it at a local HTTP server, then read the JTL back.

The decisive evidence — one line in `gen2.jtl`:

```xml
<httpSample t="2" ... s="false" lb="ShouldFail" rc="200" rm="OK">
  <assertionResult>
    <name>A_fail_body</name>
    <failure>true</failure>
    <failureMessage>Test failed: text expected to contain /THIS_STRING_IS_ABSENT/</failureMessage>
  </assertionResult>
</httpSample>
```

`rc="200" rm="OK"` but `s="false"`. The server returned a proper HTTP 200;
the assertion is the only thing that turned it into a recorded failure.

Numbers from that run:

| Measurement | Value |
|---|---|
| JMeter summary | `12 in 00:00:01 = 21.2/s ... Err: 4 (33.33%)` |
| `<assertionResult>` blocks | 12 |
| With `<failure>true` | 4 |
| `s="false" lb="ShouldFail"` | 4 |
| `s="true" lb="ShouldPass"` | 4 |
| `s="true" lb="ShouldPassNegate"` | 4 (NOT bit works) |
| Transaction Controller sample | `rm="Number of samples in transaction : 2, number of failing samples : 2"` |

Without those 4 assertions all 12 samples would be `s="true"`, `errorPct`
would report `0.00%`, and reported p95 would be the p95 of error responses —
error responses usually return **faster** than real ones, so the report
looks better than reality. This is the entire reason `create_test_plan`
emits a top-severity warning when it counts 0 assertions, and
`analyze_test_plan` rates it `error`.

**`<assertionResult>` format in XML JTL.** `jmeter.properties` line 503 says
`assertion_results_failure_message` only affects CSV output;
`assertions=true` (line 521) is the default. `SampleResultConverter` bytecode
shows assertions are written as **child elements**, not attributes, with the
4 fields of `AssertionResult`: `name`, `failure`, `error`, `failureMessage`.
This is why the JTL parser must descend into child nodes to get
`failure_message` — the first version only read attributes so
`failure_message` was always empty and every assertion report was lost.

**`Asserion.test_strings` — the misspelling is the correct one.** This key is
missing one `t` in JMeter's own source (`ResponseAssertion.TEST_STRINGS`) and
in every shipped template. Writing it correctly makes JMeter read an **empty**
list: the assertion still exists, reports no error, checks nothing, every
sample passes. `analyze_test_plan` catches exactly this case.

**Open Model Thread Group property names, read from bytecode.** `javap` on
`OpenModelThreadGroup` does **not** yield property names: Kotlin assigns them
in `<clinit>` from the schema object. `OpenModelThreadGroupSchema` had to be
decompiled; its constant pool contains `OpenModelThreadGroup.schedule` (#10)
and `OpenModelThreadGroup.random_seed` (#31). A wrong name here is the most
dangerous silent error in the package: JMeter runs **0 threads**, finishes
"successfully", JTL is empty. Verified with two runs — `omtg.jmx` produced
samples, `omtg_badprop.jmx` produced `Starting 0 threads for group OMTG-bad`
and 0 samples. `analyze_jmeter_log` looks for exactly that string and sets
`usableResults: false`.

## 7. `enabled="false"` propagates down the whole subtree

This bug was made by the first lint version itself. In JMX, an element's
children do not live inside that element — they live in the `hashTree`
**immediately after** it:

```xml
<ThreadGroup testname="TG-OFF" enabled="false"> ... </ThreadGroup>
<hashTree>
  <HTTPSamplerProxy testname="S" enabled="true"> ... </HTTPSamplerProxy>
  <hashTree>
    <ResponseAssertion enabled="true"> ... </ResponseAssertion>
```

Checking only each element's own `enabled` still counts samplers and
assertions inside a disabled thread group as active. The concrete
consequence: a plan whose only assertion sits inside a disabled thread group
would be reported as "has assertions" — exactly the wrong conclusion this
tool exists to prevent.

Fixed by traversing from the root, and when an `enabled="false"` element is
found, excluding its immediately-following `hashTree` from the active set.
Verified with a purpose-built JMX: `TG-OFF` (disabled, contains an
assertion) + `TG-ON` (enabled, no assertion) → `assertionCount: 0` and an
`error` "NO ASSERTIONS", exactly as expected.

## 8. Two bugs in the runner found by a real run

Both were **impossible** to find by reading code or unit tests — they
required running real JMeter on Windows.

**Bug 1 — `Unable to access jarfile ...jmeter.batApacheJMeter.jar`.**
`bin/jmeter.bat` last line:

```bat
%JM_START% "%JM_LAUNCH%" %ARGS% %JVM_ARGS% -jar "%JMETER_BIN%ApacheJMeter.jar" %JMETER_CMD_LINE_ARGS%
```

`jmeter.bat` treats `JMETER_BIN` as the bin *directory* and it must end with
a separator (its own comment on line 28 says so). But the most natural way
to set the variable is pointing at `bin/jmeter.bat`. The bat then concatenates
into `...\bin\jmeter.batApacheJMeter.jar` and dies before reading the test
file. Fix: the child env overrides `JMETER_BIN` = bin directory + `os.sep`,
and overrides `JMETER_HOME` to match the launcher in use so jars from a
different version are not loaded.

**Bug 2 — failure reported as success.** `jmeter.bat` on error:

```bat
:pause
echo errorlevel=%ERRORLEVEL%
pause
```

The whole `.bat` file's exit code becomes `pause`'s exit code, i.e. `0`. The
parent process sees `returncode: 0` while JMeter never ran anything. The
`echo` line is the only place the real error code survives. Fix: read it
back from stdout. Along with `stdin=DEVNULL` so `pause` does not sit waiting
for a keyboard until timeout.

## 9. `heap_mb` — the heap actually changes, measured via `jmeter.log`

The launcher only applies defaults **when the variable is unset**
(`bin/jmeter.bat:148-151`):

```bat
if not defined HEAP (
    set HEAP=-Xms1g -Xmx1g -XX:MaxMetaspaceSize=256m
)
```

So passing `HEAP` via env is an override, not a file edit. But "setting an
env var" and "the JVM receiving it" are different things, so it had to be
measured. `JMeter` writes a `Max memory` line into `jmeter.log` at startup —
that is the JVM's own number, not ours:

| `heap_mb` | Generated `-Xmx` | `Max memory` in `jmeter.log` | rc |
|---|---|---|---|
| (unset) | `HEAP` not set | **1024 MB** (launcher default) | 0 |
| `256` | `-Xms256m -Xmx256m` | **256 MB** | 0 |
| `2048` | `-Xms2048m -Xmx2048m` | **2048 MB** | 0 |

Three real `jmeter -n` runs, same JMX. Value read from
`o.a.j.JMeter: Max memory =<bytes>` divided by `1024²`.

`-Xms` = `-Xmx` is deliberate: a heap that grows mid-run triggers extra GC,
and measurement time gets polluted by JMeter itself rather than the server.
`MaxMetaspaceSize` = `heap_mb / 4`, clamped to `[256, 1024]` MB.

Bounds `128..65536`: setting `-Xmx` larger than physical RAM means the JVM
**does not start**, and that error appears only after the launcher was
invoked so it is hard to read. `bool` is rejected separately because
`isinstance(True, int)` is `True` in Python.

`generate_report`/`build_html_report` also accept `heap_mb`, and that is
where it matters more: `-g` loads the entire JTL to compute percentiles and
draw charts, so a multi-hundred-MB JTL dies with `OutOfMemoryError` on the
default heap — the test finished, the data is intact, but the report cannot
be built.

## 10. Sampler timeouts + three timers — verified via `javap`, templates, and a real run

Three things that existed in the JMX builder but were unreachable from any
tool, plus the sampler's two timeout properties, were all verified the same
way: names must be read from the installation, not guessed from docs.

**Sampler timeouts.** `javap` on `HTTPSamplerBase` yields exactly these
constants: `CONNECT_TIMEOUT = "HTTPSampler.connect_timeout"`,
`RESPONSE_TIMEOUT = "HTTPSampler.response_timeout"`,
`AUTO_REDIRECTS = "HTTPSampler.auto_redirects"`,
`USE_KEEPALIVE = "HTTPSampler.use_keepalive"`. The default values `5000` /
`30000` are not self-chosen — they are exactly the two values JMeter ships in
`bin/templates/build-web-test-plan.jmx:37-38`. An empty field = empty string
= **infinite** (read from the template's own comment), so the package writes
an empty `stringProp` on `None` rather than omitting the key.

**Three timers.** Property names verified from
`lib/ext/ApacheJMeter_components.jar` and `bin/templates/ThinkTime.jmx`:

- `GaussianRandomTimer` and `UniformRandomTimer` **both** reuse the
  `ConstantTimer.delay` key for the offset + `RandomTimer.range`.
- `PreciseThroughputTimer` (TestBean → **unprefixed** properties):
  `throughput`, `throughputPeriod`, `duration`, `batchSize`,
  `batchThreadDelay`, `randomSeed`.
- `SyncTimer` (TestBean): `groupSize` (0 = all threads of the group) +
  `timeoutInMs`.

**Behavioral evidence — one real run.** Generated a JMX via
`create_test_plan` enabling simultaneously: `connect_timeout_ms=1500` at
request level, `auto_redirects=True` + `follow_redirects=False` +
`use_keepalive=False`, Gaussian Random Timer, Sync Timer (`group_size=2`),
and User Defined Variables `ENV=staging`. Then `validate_test_plan` (real
JMeter):

```
Created the tree successfully using ...\fin3.jmx
summary = 4 in 00:00:02 = 2.4/s ... Err: 4 (100.00%)
returncode = 0
```

JMeter read the whole tree; no `ERROR`/`Unknown` lines in `jmeter.log`. All
4 samples failed with `org.apache.http.conn.HttpHostConnectException` —
**exactly as expected** since nothing listens on `127.0.0.1:18222`; what
needed proving was that the tree loads and samplers run, not that the
connection succeeds. Reading the generated JMX back confirmed every property
present with the right value, and `ENV` inside
`TestPlan.user_defined_variables`.

In the same session, two contradictory configurations were rejected through
the real JSON-RPC path: enabling both `follow_redirects` and
`auto_redirects`, and enabling `throughput_per_min` together with
`precise_throughput_per_sec`.

**Two "runnable but meaningless" warnings have inferred evidence, not
measurement.** `create_test_plan` warns when `sync_group_size` exceeds total
threads with `timeout=0` (the group never fills → hangs forever, empty JTL,
JMeter reports no error), and when `precise_throughput_per_sec` exceeds the
theoretical cap `threads / think_time` (the timer can only slow down, it
cannot create threads). These two checks cannot be measured with one run —
they only occur on misconfiguration — so they are locked by unit tests on
the warning strings themselves.

## 11. Config elements + logic controllers — property names from `javap` and SaveService

Three config elements (Cache / Auth / DNS) and four logic controllers
(If / While / OnceOnly / Throughput) were all verified the same way: build
the element in the 5.6.3 GUI, save as `.jmx`, read back exactly what
`SaveService.saveTree` writes — then cross-check constant pools with
`javap`. The hard part: property names **mix** prefixed and unprefixed forms
within the same element; guessing uniformity is wrong.

**HTTP Cache Manager** (`guiclass="CacheManagerGui"`, `testclass="CacheManager"`):

- `boolProp clearEachIteration`, `boolProp useExpires` — **unprefixed**.
- `boolProp CacheManager.controlledByThread` — **prefixed**.
- `intProp maxSize` — default `5000`.

This prefix mix cannot be derived from the class name; it is exactly the
form SaveService writes.

**HTTP Authorization Manager** (`guiclass="AuthPanel"`, `testclass="AuthManager"`):

- `collectionProp AuthManager.auth_list` contains
  `elementProp name="" elementType="Authorization"` entries.
- Each Authorization: `Authorization.url/username/password/domain/realm/mechanism`
  (all `stringProp`). `mechanism` stores the enum **name**
  (`Mechanism.name()`: `BASIC`/`DIGEST`/`KERBEROS`/`BASIC_DIGEST`), not the
  ordinal — writing a number is a silent error.
- `boolProp AuthManager.clearEachIteration`, `boolProp AuthManager.controlledByThreadGroup`.

**DNS Cache Manager** (`guiclass="DNSCachePanel"`, `testclass="DNSCacheManager"`):

- `collectionProp DNSCacheManager.servers` is always present, empty.
- `boolProp DNSCacheManager.clearEachIteration`, `boolProp DNSCacheManager.isCustomResolver`.
  `isCustomResolver` must be enabled when static hosts exist — otherwise
  JMeter ignores the `hosts` table and the declared mapping has no effect.
- `collectionProp DNSCacheManager.hosts` contains
  `elementProp name="<hostname>" elementType="StaticHost"` with
  `StaticHost.Name` / `StaticHost.Address`. SaveService sets the elementProp
  `name` to the hostname itself, not empty like auth_list.

**Logic controllers.** Property names read from the corresponding constant
pools:

- `IfController` (`guiclass="IfControllerPanel"`): `IfController.condition` (stringProp),
  `IfController.evaluateAll`, `IfController.useExpression` (boolProp).
- `WhileController` (`guiclass="WhileControllerGui"`): `WhileController.condition`.
- `OnceOnlyController` (`guiclass="OnceOnlyControllerGui"`): **no properties** —
  an empty tag. Adding an imaginary property here skews the tree.
- `ThroughputController` (`guiclass="ThroughputControllerGui"`): `intProp ThroughputController.style`
  (from bytecode: `BYNUMBER=0`=count, `BYPERCENT=1`=percent), `boolProp ThroughputController.perThread`,
  `intProp ThroughputController.maxThroughput`. `percentThroughput` is written
  by SaveService as a **full `FloatProperty` tag** (`<name>`/`<value>`/
  `<savedValue>`), NOT an attribute `floatProp` — the easiest point to get
  wrong. Both (`maxThroughput` and `percentThroughput`) are always written;
  only one takes effect depending on `style`.

**Tree structure.** Logic controllers change structure: the samplers they
wrap live in the `hashTree` **immediately after** the controller, not as
siblings of the controller. The emitter writes flat samplers first, then each
controller with its own sampler-containing hashTree — exactly how JMeter
nests the tree. Every element still needs exactly one immediately-following
hashTree, even empty (see section 7). A plan whose samplers exist only inside
logic controllers uses the explicit Python contract `requests=[]`; the
production API does not turn a required parameter optional just to cover a
missing-argument call. Metadata/warnings must flatten samplers inside
controllers: `configuredSamplerCount`, request assertions, and secret-header
checks all include them. If/Once/Throughput have finite upper bounds so they
return `samplersPerIterationIsUpperBound`/`totalSamplesUpperBound`; While can
run 0 or infinite times depending on the condition so it returns
`samplersPerIterationIsDynamic` and `totalSamplesIsDynamic`, never a wrong
upper-bound label.

## 12. Throughput Shaping Timer (jpgc-tst)

Third-party plugin, not shipped with JMeter. Class name and JMX structure
verified from two sources: the official `demo.jmx` in the plugin repo
(`undera/jmeter-plugins`, path `plugins/tst/demo.jmx`), and the source of
`JMeterPluginsUtils.tableModelRowsToCollectionProperty` read via web.

| Item | Value | Source |
|---|---|---|
| testclass / tag | `kg.apc.jmeter.timers.VariableThroughputTimer` | demo.jmx |
| guiclass | `kg.apc.jmeter.timers.VariableThroughputTimerGui` | demo.jmx |
| default testname | `jp@gc - Throughput Shaping Timer` | demo.jmx |
| root collectionProp | `name="load_profile"` | demo.jmx |
| Each row | child `collectionProp`, `name` = `ArrayList.hashCode()` of the 3 string values | demo.jmx + source |
| Each cell | `stringProp`, `name` = `String.hashCode()` of the value | demo.jmx + source |
| 3-cell order | start RPS, end RPS, duration seconds | demo.jmx |

Anchor check: the `["1","700","60"]` row in demo.jmx has
`collectionProp name="-2069981037"`, and child cells
`stringProp name="49"`, `name="54391"`, `name="1722"`.
`String.hashCode("1") = 49`, `String.hashCode("700") = 54391`, and
`String.hashCode("60") = 1722` — match.
The `name` of child `stringProp`/`collectionProp` elements is **ignored on
read-back** (SaveService reads by order, not by name), so hash values only
need to be self-consistent, not byte-identical to the GUI's.

Semantic limits: the timer only **delays** sample starts; it does not create
threads. The target unit is **sample starts/second**, not business
iterations/second. Too few threads → actual RPS below target with no JMeter
error.

### Preflight and validation

The plugin probe does not guess file names like `jpgc-tst-2.10.jar`; it looks
up the exact entry `kg/apc/jmeter/timers/VariableThroughputTimer.class`. The
probe simulates the 5.6.3 launcher: only lowercase `.jar`-suffixed JARs in
`lib`, `lib/ext`, `lib/junit`, then the effective
`search_paths`/`user.classpath`/`plugin_dependency_paths` for the run. Loose
classes and ZIPs in standard dirs do not count as loadable; ambient
`CLASSPATH` is not treated as a class source because the official launcher
uses `java -jar`. Three-state result:

- `available`: exactly one class definition found, with the archive recorded;
- `missing`: the entire standard classpath was readable and the class is
  certainly absent;
- `unknown`: custom launcher/path outside inspection range, corrupt archive,
  or the class defined in multiple JARs so load order could pick the wrong
  version.

Only `missing` blocks before the subprocess. `unknown` still lets JMeter try
to load to avoid false negatives. JMeter picks the concrete XML type from the
`class` attribute, or from tag/alias when absent; `testclass` is only
restored after the object exists so a generic tag carrying only `testclass`
is not misreported as a plugin. A concrete element — even `enabled=false` —
is still a requirement: the XML parser must deserialize the class before
knowing it is disabled. Runtime errors are additionally detected via
`CannotResolveClassException`, `ClassNotFoundException`, and
`NoClassDefFoundError`.

Profiles imported from external JMX reuse the same `ThroughputShapingStep`
and `TimerSpec` as the emitter. So analyzer and creator both reject: missing/
empty profile, wrong column count, NaN/infinity, negative RPS, non-positive-
integer duration, and all-zero profiles. Only valid profiles feed
duration/peak computation; plugin requirements are still reported even for
broken profiles. Conformance additionally rejects a leading all-0-RPS phase
because the first sample cannot determine `testStarted`, and rejects active
non-HTTP samplers when TST is at TestPlan scope because the timer governs
samplers the checker only matches by HTTP labels.

### Requested-vs-achieved RPS verification

`check_throughput_profile` uses `Sample.timestamp_ms`, verified earlier in
this document as the sampler **start** time. For a step of length `d`, the
target curve is:

```text
r(t) = r0 + (r1-r0) * t/d
N[a,b] = r0*(b-a) + (r1-r0)/(2d) * (b²-a²)
```

The tool splits at both bucket boundaries and step boundaries, so it never
averages wrongly across two phases. A bucket passes when:

```text
abs(achieved_count - requested_count)
    <= max(1 sample, requested_count * tolerance_pct / 100)
```

Failed HTTP samples still count as sample starts. Synthetic Transaction
Controller labels are excluded; colliding labels and
`TransactionController.parent=true` are rejected because the JTL lacks the
information to distinguish leaf samples. `ok` only says the analysis ran.
`passed` requires simultaneously: every bucket passes, every phase's
aggregate passes, the whole-profile total passes, and no matched samples
after the profile. Phase/overall aggregates use the same tolerance but are
not subject to the per-bucket 1-sample floor repeated, so time cannot be
sliced to hide a long under-delivery.

The throughput path uses strict JTL parsing: timestamp/elapsed/success are
required and malformed values fail the analysis instead of silently dropping
samples; UTF-8 BOM in CSV/XML is accepted, CSV labels keep their whitespace
to match `testname` exactly. Bucket counts and any non-finite integral are
blocked before allocating large output.

The tool assumes `sampleresult.timestamp.start=true`. The JTL does not store
a `testStarted` timestamp, so the zero mark is the first matching HTTP
sample. This is a limit reported explicitly in `originSource`/`notes`: JTL
alone cannot detect pre-first-sample under-delivery. The formula above
integrates the ideal continuous curve; the real plugin looks up rates on
whole-second inclusive ticks, so slight drift near phase boundaries is
possible — the output states this rather than pretending the two models are
identical.

`create_test_plan` warns when TST runs alongside a thread group with finite
loops: the timer only throttles, it does not keep the group alive for the
whole schedule. The recommended configuration is `loops=-1` with a
`duration_sec` covering the profile; post-run conformance is the real
evidence of meeting RPS.

`TestRealJmeterLoadsAndRunsThroughputShapingTimer` in `tests/real_jmeter_test.go` is the optional runtime verification: 1 RPS,
2 seconds, loopback `127.0.0.1` only; auto-skips when JMeter/class is missing
and installs nothing. When run, it requires exit code 0, a JTL with
successful samples, no class-load errors in the log, then calls
`throughput.CheckFiles` (conformance) with `bucket_sec=1`: `requestedCount=2`,
`achievedCount` within 1..3 and `passed=true` — the real plugin must hit the
promised RPS, not merely "run".

## 13. `validate_test_plan` — bounded CLI transformation

Reading JMeter bytecode/call flow shows the three `testplan_validation.*`
properties are only applied after the GUI sets `RunMode.VALIDATION`;
`jmeter -n -J...` does not enter that mode on its own. The old version passed
the properties then ran the original JMX, which could accidentally run full
load.

`jmx.BuildValidationPlan` fixes a **copy of the XML** before invoking JMeter:

- every standard Thread Group becomes 1 thread, ramp/delay 0, scheduler off,
  main/nested Loop Controllers become exactly 1 iteration;
- Open Model Thread Groups are converted in-place into standard Thread
  Groups so sibling `hashTree`s containing samplers stay intact;
- every timer is disabled, `TestPlan.serialize_threadgroups=true`;
- active While/Runtime/ForEach/Include/Module controllers, plugin/setup
  thread groups, non-HTTP samplers, TestAction, JSR223/BeanShell/BSF elements
  and `__groovy`/`__BeanShell`/`__javaScript`/`__jexl*` functions are
  rejected fail-closed;
- dynamic/unknown HTTP methods are rejected; only GET/HEAD/OPTIONS by
  default. POST/PUT/PATCH/DELETE only run when the caller explicitly passes
  `allow_state_changing_requests=true`.

The server writes a temporary JMX next to the source so relative CSV/paths
resolve the same as the source file, closes the file before spawning
(mandatory on Windows), then deletes it in `finally` even when the runner
throws. JTL/log use unique temporary names so old artifacts are never
deleted or overwritten. Source bytes are unchanged. The JTL is parsed
strictly; missing/empty/corrupt file, zero samples, failed samples, timeout,
or nonzero exit all yield `ok=false`.

`internal/jmx/jmx_validation_test.go` and `internal/server/validation_server_test.go` lock the invariants above, including
multiple groups, Open Model sibling trees, timers at every scope,
unsafe-method opt-in, script functions hidden in properties, cleanup on
exception, no overwriting old JTLs, and zero/failed samples. This is a
finite smoke test but still sends real requests; target authorization
remains a mandatory requirement.

## 14. Model extensions: typed Open profile, `scenario_groups`, arrival conformance

### Typed profile vs raw DSL

`open_model_profile` compiles to DSL matching the JMeter 5.6.3 grammar
(sources: component reference and `OpenModelThreadGroup.kt`): rate defaults
to 0, `random_arrivals` / `even_arrivals` / `pause`, a rate after an action
defines the end-rate, consecutive actions keep the rate, `rate(0)` may omit
the unit, `/* */` and `//` comments accepted. The validator rejects tokens
outside the grammar (including executing functions like `__groovy`) —
proven by `TestCreatePlanRejectsMalformedRawOpenSchedule` in `internal/server/load_model_server_test.go`.
Typed profiles are checked: finite non-negative rates, positive integer
durations, phase continuity, at least one positive phase, and
`random`/`even`/`pause`-zero-rate. Open model combined with
`stages`/`num_threads`/`duration_sec` is a clear error rather than silently
dropped. `ThreadGroupSpec` now accepts exactly `int` for
num_threads/ramp/loops/duration/startup_delay (`bool` and floats rejected) —
`internal/server/load_model_server_test.go` (`TestStagesRejectNonIntegerValuesWithoutTruncating`) locks these cases.

### Runtime: Open Model on JMeter 5.6.3

Two real behaviors observed in the loopback run:

- The log `Starting 0 threads for group …` is **normal** for open model
  groups (threads are created dynamically per arrival). It must not be
  treated as a failure signal.
- `jmeterengine.force.system.exit=true` is set for open model plans: JMeter
  leaves a housekeeping executor alive ~60 seconds after the test; without
  it the process hangs until timeout. Caller overrides are respected.

### `scenario_groups` — structural evidence

`internal/server/scenario_groups_test.go` locks: independent closed/open groups with
scoped setup (headers, variables, cookie manager, timers, assertions,
transactions), literal values not entangled with shared `__P(threads,…)`,
`serialize_threadgroups=false`, rejection of legacy mixing
(`thread_groups`/`requests`/`transaction_*`), empty group/flow, open group
plus rate timer, TestPlan-scope rate timer plus local timer, duplicate names,
wrong model, open group missing schedule, closed-only fields in an open
group, `parameterize=true` with `scenario_groups`, and the union of
`requiredPlugins` (`jpgc-tst` only appears when a group uses TST).
`derived.model` = `closed`/`open`/`mixed`, `closedPeakThreads` computed over
time, per-group warnings prefixed with the group name.

### Arrival conformance (Open Model)

`check_throughput_profile` with `arrival_marker_label` compares **iteration
starts**, not sample starts: the marker must be the open group's first HTTP
sample, exactly once per iteration, HTTP-only plan, main loop = 1, not under
a dynamic controller, no Transaction Controller label collision. A 5-request
flow at 10 iterations/s produces ~50 HTTP samples/s so counting every request
as an arrival is impossible. Failed marker samples still count as arrivals
(the JTL still records the failed sample's timestamp). The result reports
`arrivalMarkerLabel`, zero mark = first matching marker, target unit
"iteration starts per second" (different from TST's "sample starts per
second"). The `internal/throughput/throughput_test.go` suite locks: correct marker
counting, explicit end-rate, sub-second pause and empty buckets, missing/
wrong-case/whitespace markers, duplicate markers, non-first-sample markers,
markers under dynamic controllers, main loop > 1, leading zero phase,
transaction label collision, `ok=true` with `passed=false` on
under-delivery.

## 15. Execution safety: existing JMX and CSV

### Host allow-list at the run layer

`create_test_plan` only checks the host at plan-generation time. `run_test`
and `validate_test_plan` now call `jmx.ExtractHttpTargets` to re-read the JMX
itself before spawning a process: it collects the domain of every enabled
`HTTPSamplerProxy` and HTTP Request Defaults (`ConfigTestElement`
guiclass `HttpDefaultsGui`), strips a `:port` suffix if the domain carries
one, and skips disabled elements. A domain containing `${...}` cannot be
statically proven → blocked with the variable list and remediation
instructions. When `JMETER_MCP_ALLOWED_HOSTS` is unset, the check is
completely off (legacy behavior). Locked by
`internal/server/host_csv_safety_test.go`: out-of-list JMX blocked before the
subprocess (0 runner calls), `.corp.test` subdomains allowed, runtime
variables blocked, no allow-list = legacy behavior, `validate_test_plan`
also blocks. Location-based redirects and runtime-decided hosts still need
a firewall — the limit is documented in the README.

### CSV inside the sandbox

`create_test_plan` (both legacy and `scenario_groups`) rejects literal
`filename` values outside `JMETER_MCP_WORKDIR`; relative paths are resolved
to absolute inside the sandbox before the JMX is written; `${__P(...)}` is
kept verbatim because the value is decided by the operator at run time. The
fail-closed gate `csvFilenameAllowedExpression` only allows `${...}`
segments of the `__P(key,...)` form; `__groovy`/`__BeanShell`/`__javaScript`/
`__jexl` inside a filename are blocked because they execute arbitrary code
when JMeter reads the CSV — unlike the host check ("cannot prove"), this is
"can execute code", so it is hard-blocked. Multiple `${__P(...)}` segments
mixed with literals are allowed if every segment is `__P`.
`internal/server/host_csv_safety_test.go` locks literal-outside-sandbox, multiple
`__P` segments, and all four script-function types being blocked.

### Real loopback runtime, plugin-free

`tests/real_jmeter_test.go` (JMeter 5.6.3, HTTP server on 127.0.0.1,
auto-skips when JMeter is missing) proves the current emitter really runs:

- closed: 2 threads × 2 loops × 1 sampler = exactly 4 leaf samples;
- open: `rate(2/sec) even_arrivals(3 sec)` produces a non-empty JTL, log
  contains `Starting OpenModelThreadGroup#` and `There will be no more
  events`;
- mixed: closed and open groups run in parallel, labels distinguish both
  sides correctly, closed = 4 samples, open within the recorded range;
- correlation: POST /login → regex extractor captures `TOKEN` → GET /me with
  header `X-Token: ${TOKEN}` passes assertions, every sample successful.

## 16. Request paths must not bypass the host allow-list

`create_test_plan` checks `host` against `JMETER_MCP_ALLOWED_HOSTS`, but
JMeter accepts absolute URLs in `HTTPSampler.path`; allowing
`https://other-host/path` could let that URL override the checked HTTP
Request Defaults. `HttpRequest` therefore only accepts relative paths
starting with exactly one `/`, and rejects `//host/path` and paths without a
leading slash. Host/protocol must go through dedicated fields. Unit tests
cover both the JMX layer and the MCP layer: no file is written when the
declared host is in the allow-list but the path points at another host.

## 17. Copyright

`reference/qainsights/` (`QAInsights/jmeter-mcp-server`, HEAD `c448d77`) —
**LICENSE: NONE**. Read only to understand the tool surface; no code copied.
`reference/canyonlabz/` (`canyonlabz/mcp-perf-suite`, HEAD `f9637e9`) — MIT,
used to cross-check the `calc_mode` mapping. The historical Python
implementation portions were rewritten; the current runtime is Go-only.
