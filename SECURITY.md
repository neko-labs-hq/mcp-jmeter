# Security Policy

## Reporting a vulnerability

Please **do not** open a public issue for security vulnerabilities. Instead:

- Open a [GitHub Security Advisory](../../security/advisories/new) (private
  vulnerability reporting), or
- Contact the maintainer via the contact info on the repository profile.

When reporting, please include: version/commit, environment (OS, JMeter
version), reproduction steps, and expected impact (reading files outside the
sandbox, code execution, credential exposure, etc.).

## Known scope

- **JMX is an untrusted-code risk**: JSR223/BeanShell/OS Process samplers can
  execute arbitrary code in the child JVM. Distributed workers block them via
  `internal/jmxpolicy` (fail-closed); the local MCP side only warns via
  `analyze_test_plan`. Do not run untrusted JMX with `JMETER_MCP_ALLOW_RUN=1`
  on a machine holding sensitive data.
- **JMX/JTL are plaintext**: literal credentials in files are a permanent
  leak. Use `${__P(...)}`; `create_test_plan` warns about literal auth
  headers.
- **Non-Linux POSIX orphan containment is limited**: on macOS/BSD, if a
  worker process is force-killed (`SIGKILL`, crash, power loss), the child
  JMeter JVM may survive as an orphan and keep generating load. On Windows,
  the Job Object (`PROC_THREAD_ATTRIBUTE_JOB_LIST`) cleans up the whole
  process tree. On Linux, `internal/runner` (`linux_orphan_linux.go`) uses
  `PR_SET_PDEATHSIG` with a `/bin/sh` process-group guardian (`kill -KILL 0`
  on parent death) verified by kill-tests on WSL2 Ubuntu (`TestLinuxOrphanContainmentKillsGrandchildOnParentSIGKILL`).
  **Do not deploy distributed workers on non-Linux POSIX production** until
  equivalent containment exists with kill-tests on that environment. The
  non-Linux local POSIX MCP server has the same class of gap in a narrower
  form: normal cancel/timeout paths kill the process group via ctx, but if
  the MCP process itself is `SIGKILL`ed or crashes, that cleanup never runs.
- **Distributed trust boundary**: the coordinator trusts artifacts by content
  hash; workers enforce JMX policy before running; heartbeat/complete must
  match `attempt` + `leaseToken`. The S3 artifact store uses conditional
  create.
- **MCP stdio**: stdout is the protocol — never log to stdout; EOF on stdin
  cancels in-flight executions.

## Existing defenses (summary)

- `JMETER_MCP_WORKDIR` sandbox: path traversal and files outside the workdir
  are rejected.
- `JMETER_MCP_ALLOWED_HOSTS`: fail-closed allow-list in both
  `create_test_plan` and `run_test`/`validate_test_plan`.
- `JMETER_MCP_ALLOW_RUN=0`: analysis-only mode.
- Distributed: artifact content-hash, lease fencing by attempt+generation,
  dead-letter after max attempts, per-submitter quota + rate limit, optional
  mTLS.
- A panic inside a tool handler does not leak panic values/credentials —
  stderr logs use a diagnostic id.
