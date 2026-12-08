# Distributed Coordinator/Worker Protocol

> Status: **production pilot — single-coordinator, non-HA**. One coordinator
> plus multiple workers is the supported configuration; multiple coordinator
> replicas require leader election, which is not implemented.

The distributed layer is an optional HTTP tier. The stdio MCP server and the
19 single-node tools are unchanged. The coordinator accepts jobs; workers run
JMeter locally. Artifacts are addressed by key in the artifact store — no
local paths travel over the wire.

A sample Docker topology lives in [`deploy/README.md`](../deploy/README.md),
including `Dockerfile.coordinator`, `Dockerfile.worker`, and `compose.yaml`.
Workers only open an optional internal metrics port; all
coordination/artifact traffic is outbound to the coordinator. Compose uses
the `worker-*` principal pool for dynamic hostnames and still keeps SQLite
single-writer, so the non-HA label is unchanged.

## Binaries

```bash
# Coordinator
JMETER_COORDINATOR_DB=./data/coordinator.db \
JMETER_COORDINATOR_AUTH_FILE=./credentials.json \
JMETER_COORDINATOR_ARTIFACT_ROOT=./artifacts \
go run ./cmd/mcp-jmeter-coordinator

# Worker
JMETER_COORDINATOR_URL=http://127.0.0.1:8090 \
JMETER_WORKER_ID=worker-1 JMETER_WORKER_SECRET=... \
JMETER_BIN=.../bin/jmeter.bat \
go run ./cmd/mcp-jmeter-worker
```

## Coordinator configuration

| Env | Default | Meaning |
|---|---|---|
| `JMETER_COORDINATOR_ADDR` | `127.0.0.1:8090` | Bind address. Production should sit behind a TLS reverse proxy. |
| `JMETER_COORDINATOR_ALLOW_INSECURE` | — | Allow binding **non-loopback** without auth. By default the coordinator refuses to start (`fatal`) when the addr is not loopback and `AUTH_FILE`/`TOKEN` is missing; only set `1`/`true` when another protection layer exists. |
| `JMETER_COORDINATOR_DB` | — (memory) | SQLite path. Unset → in-memory dev store (queue lost on restart). |
| `JMETER_COORDINATOR_LEASE_SEC` | `30` | Lease heartbeat duration per claim. |
| `JMETER_COORDINATOR_MAX_ATTEMPTS` | `3` | Max attempts before a job → `expired`. |
| `JMETER_COORDINATOR_GLOBAL_QUOTA` | `0` (off) | Total jobs in assigned/running/cancelling across all workers; when full, claim returns 429. |
| `JMETER_COORDINATOR_SUBMITTER_QUOTA` | `0` (off) | Max non-terminal jobs (queued+active) per authenticated submitter; when full, submit returns 429. |
| `JMETER_COORDINATOR_SUBMIT_RATE` | `0` (off) | Max submits/minute per principal (token bucket, burst = rate); exceeded → 429. |
| `JMETER_COORDINATOR_ARTIFACT_ROOT` | `./jmeter_artifacts` | FileArtifactStore directory. |
| `JMETER_COORDINATOR_MAX_ARTIFACT_MB` | `512` | Per-object upload limit. |
| `JMETER_COORDINATOR_ARTIFACT_RETENTION_HOURS` | `0` (off) | Hourly cleanup of artifacts older than N hours. |
| `JMETER_COORDINATOR_S3_ENDPOINT` | — | host[:port] S3/MinIO/R2 — enables the S3 backend instead of the filesystem. |
| `JMETER_COORDINATOR_S3_BUCKET` | — | Bucket (created if missing). |
| `JMETER_COORDINATOR_S3_ACCESS_KEY` / `_S3_SECRET_KEY` | — | Static credentials. |
| `JMETER_COORDINATOR_S3_REGION` | `us-east-1` | Region (MinIO/R2 use the default). |
| `JMETER_COORDINATOR_S3_USE_SSL` | `true` | `false` for dev MinIO without TLS. |
| `JMETER_COORDINATOR_S3_PREFIX` | — | Key prefix, e.g. `jmeter/` — multiple coordinators can share one bucket. |
| `JMETER_COORDINATOR_AUTH_FILE` | — | Per-principal JSON credentials (recommended for production). |
| `JMETER_COORDINATOR_TOKEN` | — | Legacy shared token (admin role). Dev/trusted networks only. |
| `JMETER_COORDINATOR_TLS_CERT` + `JMETER_COORDINATOR_TLS_KEY` | — | Enable TLS for the server. |
| `JMETER_COORDINATOR_TLS_CLIENT_CA` | — | CA bundle verifying client certs → enables mTLS (RequireAndVerifyClientCert). |

## Worker configuration

| Env | Default | Meaning |
|---|---|---|
| `JMETER_COORDINATOR_URL` | required | Coordinator URL |
| `JMETER_WORKER_ID` | hostname | Identity — must match `id` in the credentials file |
| `JMETER_WORKER_ID_PREFIX` | — | Prefix prepended to hostname when `JMETER_WORKER_ID` is unset (e.g. `worker-<container>` matching the `worker-*` pool) |
| `JMETER_WORKER_SECRET` | — | Per-worker secret → `Bearer <id>:<secret>` |
| `JMETER_COORDINATOR_TOKEN` | — | Legacy shared token (fallback) |
| `JMETER_WORKER_SLOTS` | `1` | Number of jobs running in parallel |
| `JMETER_WORKER_POLL_SEC` | `2` | Claim cycle |
| `JMETER_WORKER_HEARTBEAT_SEC` | `5` | Heartbeat cycle (must be << lease) |
| `JMETER_WORKER_ARTIFACT_TIMEOUT_SEC` | `300` | Deadline per artifact download/upload |
| `JMETER_WORKER_WORKDIR` | temp | Per-job isolated workspace directory |
| `JMETER_WORKER_MAX_ARTIFACT_MB` | `512` | Limit for reading JMX and uploading output |
| `JMETER_BIN` | — | Path to the jmeter launcher |
| `JMETER_WORKER_ALLOW_UNSAFE_JMX` | — | Opt-in `1`/`true` for JMX containing JSR223/BeanShell/BSF/SystemSampler/JavaSampler/JUnitSampler/OSProcessSampler/IncludeController, IfController JavaScript/non-pure-variable conditions, or `__groovy`/`__beanshell`/`__javascript`/`__jexl*` functions. Default is **reject** (job fails with a `jmx.policy` error). |
| `JMETER_WORKER_TLS_CA` | — | CA bundle verifying the coordinator (required with TLS). |
| `JMETER_WORKER_TLS_CERT` + `JMETER_WORKER_TLS_KEY` | — | Client cert for mTLS — identity = CN. |
| `JMETER_WORKER_METRICS_ADDR` | — (off) | Bind `host:port` → expose `/metrics` + `/healthz` on the worker (Prometheus scrape). |

## Lifecycle

```text
queued -> assigned -> running -> succeeded
                         |      -> failed
                         +----> cancelling -> cancelled
assigned/running --lease expired--> queued (attempt+1, generation+1 on reclaim)
queued + attempt == maxAttempts --> expired  (dead-letter)
```

Each claim issues a fresh `leaseToken` and increments `generation` (never
reset). `attempt` is the retry budget; `generation` is the output namespace.
Heartbeats and completion must send the exact `(attempt, leaseToken)` pair of
the current claim — a completion from an older attempt gets
`409 Conflict` and cannot close a job that was reclaimed, even by the same
worker.

An `expired` job is never claimed again — it is the explicit dead-letter for
ops. `requeue` resets `attempt` to 0 but keeps `generation`; the next claim
increments `generation`, so new output never writes into the previous run's
immutable keys.

## Authentication

`FileAuthenticator` reads JSON:

```json
{"principals": [
  {"id": "worker-1", "role": "worker",    "secret": "..."},
  {"id": "worker-*", "role": "worker",    "secret": "pool-secret"},
  {"id": "mcp",      "role": "submitter", "secret": "..."}
]}
```

- Credentials are sent as `Authorization: Bearer <id>:<secret>`.
- `id` may use a `worker-*` pattern for replicas with dynamic container
  hostnames; the pattern only applies to bearer workers, and a request
  matching multiple patterns is rejected. A pattern is a shared credential
  pool — it does not prove each replica's unique identity; use exact IDs or
  mTLS when worker isolation matters.
- `role: worker` — only touches its own records: register (empty ID → takes
  the authenticated id), claim, heartbeat, complete (body.workerId must
  match). Artifacts: may only **read inputs** of jobs currently assigned to
  it and **write outputs** under that job's prefix; cannot read/write other
  namespaces.
- `role: submitter` — submit/cancel/get/requeue **only jobs it created**,
  list workers, artifacts within its own input namespace plus outputs of its
  submitted jobs, /metrics. `GET /jobs` returns only the current principal's
  jobs.
- `role: admin` — every endpoint (only for the legacy shared token /
  tooling).
- No authenticator → every principal is nil and the coordinator runs in dev
  mode; production is only allowed on loopback (see
  `JMETER_COORDINATOR_ALLOW_INSECURE`).
- `/healthz` and `/readyz` are public. `/metrics` requires submitter+; it
  includes `mcpjmeter_global_quota` and remaining slots (`-1` when disabled).
- The file is checked by content fingerprint on every request → rotate/revoke
  takes effect immediately even if the filesystem preserves mtime, without a
  restart.
- `"sha256": "<hex>"` replaces `"secret"` so the file holds no plaintext.
- `"tls": true` → the principal authenticates only via client cert (mTLS, see
  below). Each principal must have exactly one of `secret`/`sha256`/`tls`; a
  malformed file (unknown role, duplicate id, missing/extra credential) →
  fail-closed, every request 401.

## Artifact keys, immutability, and tenant isolation

Artifact keys are per-tenant/job capabilities, not free-form paths:

```text
inputs/<sha256(principalID)[:16]>/<sha256(file)>/<basename>
jobs/<jobID>/run-<generation>/<file>
```

- Inputs uploaded by the MCP submitter: the namespace is a 16-hex hash of the
  principal ID, so two submitters using the same file name do not overwrite
  each other and the raw ID never leaks into the path. Content-addressed
  keys: re-uploading the same bytes returns the same ref.
- **Content addressing is enforced**: the coordinator only accepts keys of
  the exact form `inputs/<16-hex-namespace>/<sha256>/<basename>` and hashes
  the body itself before committing. A body not matching the key's digest →
  `400 Bad Request` (`ErrArtifactDigestMismatch`); the object never appears
  under the fake key. Submit also rejects non-canonical/non-content-addressed
  input keys.
- Outputs uploaded by workers: prefix `jobs/<jobID>/run-<generation>/`,
  covering JTL, `jmeter.log`, and the entire HTML report tree. `generation`
  increments on every claim and never resets on `requeue`, so a retry cannot
  overwrite the previous run's artifacts. This counter is separate from
  `attempt` (the retry budget).
- **Generation-scoped**: a worker may only PUT/GET under
  `jobs/<jobID>/run-<n>/` with `n == job.Generation` while the job is still
  active. A `run-999` key, a key without a generation segment, or an old
  generation after the job retried → `403 Forbidden`. Complete also checks
  every artifact ref matches the job ID + current generation. Complete must
  additionally match the current claim's `attempt` + `leaseToken`; otherwise
  → `409 Conflict` (including a late completion from a previous claim).
- **Immutable**: an existing key with different content → `409 Conflict`
  (`ErrArtifactImmutable`). Same content → idempotent, returns the old ref.
  There is no in-place update API; new content requires a new key (content
  hash or new generation).
- **Symlink protection** (FileArtifactStore): every operation goes through
  `os.Root` scoping inside the artifact directory, so even a symlink planted
  after the check cannot escape the root. Every component is still `Lstat`ed
  and `Open` verifies `SameFile` before reading. Keys must be canonical: no
  `\`, no `.`/`..` segments, no `//`, no control characters.
- **Authorization**: submitters may only PUT into
  `inputs/<own-namespace>/`, only GET their own inputs or outputs of jobs
  they submitted; workers may only GET inputs of jobs they hold and PUT under
  `jobs/<jobID>/run-<generation>/` while the job is active. Admin bypasses
  checks. DELETE is submitter/admin-only on objects they can read.

## mTLS

When `JMETER_COORDINATOR_TLS_*` is set:

- `TLS_CERT` + `TLS_KEY` → server TLS (MinVersion 1.2).
- Adding `TLS_CLIENT_CA` → `RequireAndVerifyClientCert`: every connection
  must present a cert signed by that CA; cert-less requests are rejected at
  handshake, **before** bearer authentication runs.
- Worker identity = client cert CN, or the last URI SAN segment
  (`spiffe://domain/worker/w1` → `w1`). The credentials-file entry must have
  a matching `id` + `tls:true`; a valid cert without an entry → 401.
- Bearer tokens are ignored on connections with a peer cert — mTLS always
  wins.
- Revoking a worker = deleting its entry from the credentials file → the next
  request gets 401. Cert expiry/CRL belongs to external CA management.

**MCP submitter mTLS.** The `submit_test`/`get_status`/`cancel_test` path
(`coordinatorClient` in `internal/server/async.go`) supports TLS/mTLS via
`JMETER_MCP_TLS_CA` (+ `JMETER_MCP_TLS_CERT` and `JMETER_MCP_TLS_KEY` when
`TLS_CLIENT_CA` enables `RequireAndVerifyClientCert`). When a client cert is
configured and `JMETER_COORDINATOR_PRINCIPAL_ID` is unset, the input
namespace identity is auto-derived from the cert's URI SAN / CN / DNS SAN so
uploaded artifacts land under the same principal the coordinator authenticates.
Set `JMETER_COORDINATOR_PRINCIPAL_ID` only to override that derived identity
(for example with the legacy shared admin token, whose derived principal would
otherwise be `shared`). Workers support mTLS via `JMETER_WORKER_TLS_CA` +
`JMETER_WORKER_TLS_CERT` + `JMETER_WORKER_TLS_KEY`.

## Endpoints

| Method | Path | Role | Purpose |
|---|---|---|---|
| GET | `/healthz` | public | Liveness |
| GET | `/readyz` | public | Readiness: store stats + artifact ping |
| GET | `/metrics` | submitter | Prometheus text (queue depth, counters, global quota) |
| POST | `/jobs` | submitter | Submit; same principal + `idempotencyKey` + payload → 200, different payload → 409; quota/rate limit full → 429 |
| GET | `/jobs` | submitter | List **own** jobs; `?status=expired` for dead-letter, `?limit=N` |
| GET | `/jobs/{id}` | submitter | Read state; another submitter's job → 403 |
| POST | `/jobs/{id}/requeue` | submitter | Return own `expired`/`failed` job to `queued`: attempt=0, generation kept |
| POST | `/jobs/{id}/cancel` | submitter | Idempotent — terminal jobs return unchanged; someone else's job → 403 |
| GET | `/jobs/{id}/artifacts` | submitter | List output artifacts of own submitted jobs |
| POST | `/jobs/{id}/complete` | worker | Only the holding worker; body must carry matching `attempt` + `leaseToken`, otherwise → 409 |
| POST | `/workers` | worker | Register (ID = authenticated identity) |
| GET | `/workers` | submitter | List workers + capabilities |
| POST | `/workers/{id}/claim` | worker | FIFO claim by submitted_at; returns `job` + `leaseToken` |
| POST | `/workers/{id}/heartbeat` | worker | `claims: [{jobId, attempt, leaseToken}]` → extends lease, assigned→running, returns `cancellingJobIds` + `lostClaims` (exact attempt/token lost) |
| PUT | `/artifacts/{key}` | submitter/worker | Immutable atomic upload (hard-link/conditional PUT), returns sha256; wrong content hash → 400, duplicate key with different content → 409 |
| GET | `/artifacts/{key}` | submitter/worker | Streaming download + X-Artifact-* headers — only keys within permitted scope |
| DELETE | `/artifacts/{key}` | submitter | Delete objects in own output/input namespace; admin unrestricted |

Every request accepts `X-Request-ID` (respects inbound, sanitizes; generates
one when absent). Coordinator logs are JSON slog to stderr with
`job_id`/`worker_id`/`request_id`. Regular requests get a 60s read/write
deadline; artifact upload/download deadlines extend per chunk rather than a
total duration, so large files are not cut mid-stream but a stalled client is
still disconnected.

## Async MCP tools

| Tool | Purpose |
|---|---|
| `submit_test` | `jmx_file` (inside workdir) → checks `JMETER_MCP_ALLOW_RUN` + `JMETER_MCP_ALLOWED_HOSTS` like `run_test` → PUT artifact → POST /jobs. Returns `{ok, job_id, status, idempotent, artifact}`. Supports `idempotency_key`, `max_attempts`, `properties`, `heap_mb`, `timeout_sec`, `generate_html_report`, `jtl_name`. |
| `get_status` | `{job_id}` → `{ok, job, status, artifacts, attempt, generation}` — artifacts include key/name/size/sha256. |
| `cancel_test` | `{job_id}` → idempotent; queued → cancelled, running → cancelling (worker receives `cancellingJobIds` via heartbeat, ctx cancel kills the process tree). |

The client-side MCP uses `JMETER_COORDINATOR_URL` plus either
`JMETER_COORDINATOR_TOKEN` (with file auth, `submitter-id:secret`) or mTLS
(`JMETER_MCP_TLS_CA` + `JMETER_MCP_TLS_CERT` + `JMETER_MCP_TLS_KEY`). Set
`JMETER_COORDINATOR_PRINCIPAL_ID` when the token does not carry a submitter
ID (e.g. the shared admin token) or to override the cert-derived namespace so
input artifacts still land in the right tenant namespace.
`JMETER_MCP_COORDINATOR_TIMEOUT_SEC` (default `30`) bounds each
submit/status/cancel request; JMX upload uses the coordinator client's own
timeout.

## Durable store

`SQLiteStore` (`JMETER_COORDINATOR_DB`): WAL mode, one connection, every
transition inside a transaction — claim/lease/complete cannot race even if
the coordinator dies mid-operation. Restart keeps the queue; the idempotency
key is a unique index with a request fingerprint so post-restart replays
still match, while reusing a key with a different payload returns 409.
`ExpireLeases` requeues jobs past their lease; exceeding `max_attempts` →
`expired`.

`MemoryStore` remains for dev/test — same `Store` interface.

## Worker JMX security policy

Workers do not trust JMX received from the coordinator. Before invoking
JMeter, the executor scans the JMX and **rejects by default** (job fails, no
retry) if it contains:

- JSR223, BeanShell, BSF, SystemSampler, JavaSampler, JUnitSampler,
  OSProcessSampler — code execution with JMeter process privileges. Class
  names are normalized to their last segment, so `org.example.JavaSampler`
  or `org.example.JSR223Sampler` are also blocked. A non-standard `class`
  property in the JMX is treated as a class declaration, not harmless
  metadata.
- `IfController` is only allowed in expression mode
  (`IfController.useExpression` must be `true`) and the condition may only be
  a literal `true`/`false` or a pure `${...}` variable reference. JavaScript
  mode (the default when `useExpression` is absent) and expressions/functions
  in the condition → rejected. This is a deliberately narrow allow-list:
  JMeter treats the condition as JavaScript unless expression mode is on.
- `IncludeController` — loads JMX outside the sandbox (including fully
  qualified names).
- JMeter functions `__groovy(...)`, `__beanshell(...)`, `__javascript(...)`,
  `__jexl(...)`/`__jexl3(...)` — even inside text or attributes.
- `CSVDataSet` pointing to an absolute path, a variable, or escaping the
  workdir; relative paths inside the job workdir are allowed.

Elements with `enabled="false"` are skipped, but only on real JMeter elements;
`enabled` on `jmeterTestPlan`/`hashTree`/`TestPlan`/`WorkBench` (structural
nodes or containers the engine does not consistently check) is not trusted —
the scanner still descends to fail closed. The scanner uses **effective
enabled**: `TestElement.enabled` (the child property) overrides the
`enabled` attribute exactly like JMeter's
`TestElementConverter.restoreSpecialProperties` + `setProperty`. This is the
final enforcement point; `analyze_test_plan` only warns the user.

Duplicate properties/attributes are **rejected plan-wide**
(`duplicate-property` / `duplicate-attribute`). JMeter's converter calls
`setProperty` for each property so later values overwrite earlier ones; if
the scanner read the first value, a safe `IfController.condition`/
`useExpression` could hide a later JavaScript one. A deliberate exception:
duplicate `elementProp` names inside `collectionProp` are collection items
(e.g. multiple HTTP parameters with the same name), not overwriting
properties.

This policy is one layer, **not a sandbox**. Because JMeter/JVM remains an
execution surface, production workers need OS-level isolation: non-root
container, read-only rootfs, all capabilities dropped, seccomp/AppArmor, no
Docker socket or home mounts, and network limited to coordinator + SUT. Only
enable `JMETER_WORKER_ALLOW_UNSAFE_JMX=1` when every submitter is fully
trusted — then the worker effectively runs arbitrary code.

## Worker resilience

- Claim/complete/heartbeat run in independent loops. Heartbeat has its own
  goroutine and per-RPC deadline, so a hung claim cannot stop lease renewal
  for running jobs (the cause of duplicate load when leases expire).
- Every RPC has a total deadline (`Client.Timeout`, default 30s; the agent
  uses `RPCTimeout`, default 10s). Artifact transfers use their own timeout.
- The worker keeps `activeSet` keyed by **claim identity**
  `(jobId, attempt, leaseToken)`, not jobId. The same job can be reclaimed by
  the same worker at a new generation while the old generation has not exited
  yet; an old result only removes/cancels its own claim, never touching the
  new execution.
- Heartbeats carry `(attempt, leaseToken)` per job. A claim that no longer
  matches (reclaimed/requeued/completed elsewhere) → the coordinator returns
  `lostClaims`; the worker cancels exactly that execution without waiting for
  the next lease.
- A local watchdog tracks each execution's lease deadline. Lease length is
  derived from `leaseExpiresAt - updatedAt` (avoids clock skew), minus a
  safety margin; the mark is computed at **claim/heartbeat RPC start**, not
  response time, so a slow response cannot push the deadline past the
  coordinator-side lease. Each successful heartbeat extends the deadline. If
  heartbeats keep failing/timing out — even without receiving
  `lostClaims`/404 — the execution is cancelled **before** the coordinator
  can hand the job to another worker. A claim response arriving after the
  deadline (lease expired while the RPC was in flight) is rejected
  **synchronously before `Execute` is called**, not just via the watchdog.
- Complete 409 → drop the local handle and continue (the job was reclaimed).
  A completion missing or with wrong `attempt`/`leaseToken` is always 409, so
  it cannot close the wrong claim.
- Transport/5xx on complete → backoff until `CompleteRetries` then drop —
  lease expiry coordinator-side still requeues the job.
- Heartbeat transport errors → not fatal; the watchdog is the load-stop
  layer. Coordinator losing the worker record (404) → the worker cancels all
  local executions because no claim remains valid.
- Register retries 5 times with backoff before giving up — a slow-starting
  coordinator does not kill a freshly booted worker.
- Cancel propagates via `cancellingJobIds` in heartbeat → cancel jobCtx →
  the runner kills the whole process tree (taskkill /T on Windows, process
  group on POSIX; on Linux `PR_SET_PDEATHSIG` + process-group guardian also
  kills grandchildren if the worker itself is `SIGKILL`ed). The same ctx also cancels in-flight artifact
  download/upload immediately, instead of waiting out
  `JMETER_WORKER_ARTIFACT_TIMEOUT_SEC`.

## Rollback

Single-node is unchanged and does not depend on the coordinator:

1. Stop accepting new jobs; wait for running jobs to finish or
   `cancel_test`/`POST /jobs/{id}/cancel`.
2. Stop `mcp-jmeter-worker` processes, then `mcp-jmeter-coordinator`.
3. Remove `JMETER_COORDINATOR_URL` from the MCP config — the 3 async tools
   become no-ops returning clear errors; the 19 single-node tools are
   unchanged.
4. Continue using `run_test` directly via the `cmd/mcp-jmeter` binary.
5. To roll back to single-node entirely, removing `JMETER_COORDINATOR_URL`
   (step 3) is enough — JMX/JTL artifacts are backward compatible.
6. Keep the SQLite DB and artifact directory for investigation or job
   recovery. Do not delete on rollback.
7. Before downgrading the coordinator, back up the DB and artifact
   directory. Do not open a migrated DB with an older binary unless release
   notes confirm schema backward compatibility.

Rollback needs no changes to JMX, JTL, `JMETER_HOME`, or single-node
allow-list config.

## Artifact backend

Two backends implement both `ArtifactStore` + `AdminArtifactStore`:

- **FileArtifactStore** (default): local filesystem, operations through
  `os.Root` scoping inside the artifact directory, commits via `os.Link`
  (not rename) so two concurrent uploads cannot overwrite each other; sha256
  computed while streaming; symlinks rejected at every component with
  `SameFile` verification before reading; retention by mtime. Only shareable
  between coordinator and workers when co-mounted — with remote worker
  machines, artifacts flow through the coordinator's HTTP PUT/GET.
- **S3ArtifactStore** (`JMETER_COORDINATOR_S3_*`): S3/MinIO/R2 via minio-go —
  path-style addressing, auto-created bucket, sha256 in object metadata
  (`x-amz-meta-sha256`), streaming GetObject, Put spooled via temp file
  (flat RAM + known Content-Length), ListObjectsV2 for List/CleanupOlderThan.
  Immutability uses **conditional create** `If-None-Match: *` (S3/MinIO/R2
  return 412, or 409 on concurrent write, instead of overwriting) plus a
  keyed in-coordinator lock so two requests on the same key cannot both see
  "not exists". The backend must support conditional writes for cross-process
  protection; the supported topology has a single coordinator so the keyed
  lock covers every writer in the system. Since the keyed lock is
  in-process, multiple coordinator replicas remain unsupported. Note:
  workers still go through the coordinator's HTTP `/artifacts/*` — the S3
  backend is the coordinator-side store, not direct worker upload.

## Docker pilot

`deploy/` contains Dockerfiles + compose for 1 coordinator + N worker
containers (outbound-only, one JMeter JVM per slot per container):

```bash
cp deploy/credentials.example.json deploy/credentials.json  # edit 2 secrets
export WORKER_POOL_SECRET='<secret for worker-*>'
docker compose -f deploy/compose.yaml up -d --build --scale worker=3
```

- Worker ID = `JMETER_WORKER_ID_PREFIX` + container hostname →
  `worker-mcp-jmeter-worker-2`, matching the `worker-*` credential pool in
  the credentials file. The pool secret authenticates **membership**, not
  unique identity — a member leaking the secret can impersonate another
  `worker-*` ID; for true per-instance identity use mTLS.
- The coordinator keeps 2 volumes: `/data` (SQLite) and `/artifacts`
  (filesystem backend). Switch to S3 via the `S3_*` env vars in compose.
- `mcp-jmeter-healthcheck` (tiny static binary) provides `/healthz` for the
  Docker HEALTHCHECK + `depends_on: service_healthy` — workers only start
  after the coordinator is ready.
- Workers expose `:9100` (metrics/healthz) on the docker network for
  Prometheus.

## Remaining production gaps

- mTLS is wired (cert→identity via CN/URI SAN); still missing: SPIFFE/SVID
  integration, CRL/OCSP checks, server-side cert hot-reload.
- Multi-replica coordinator (leader election) — SQLite is single-writer, so
  the current pilot is **single-coordinator, non-HA**.
- Multi-replica coordinator still needs leader election or a suitable
  coordination backend before dropping the non-HA label.
- The rate limiter is process-local (token bucket inside the coordinator);
  multi-replica will need a shared limiter or proxy-side quota.
