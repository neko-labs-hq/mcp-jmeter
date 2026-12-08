# Docker pilot

## All-in-one MCP image

`deploy/Dockerfile.mcp` builds a single image with JRE (Temurin 17), Apache
JMeter 5.6.3 (SHA-512 verified at build time) and the `mcp-jmeter` stdio
server — no host Java or JMeter needed. Entrypoint is the MCP server on
stdio; the runtime user is non-root (`mcpjmeter`, UID 10001) and
`JMETER_MCP_WORKDIR=/work`.

```bash
docker build -f deploy/Dockerfile.mcp -t mcp-jmeter:aio .
docker run -i --rm -v "$PWD/jmeter_workspace:/work" mcp-jmeter:aio
```

Register it as the MCP server command in the client (the `-i` flag keeps
stdio attached). Mount a workdir volume to keep JMX/JTL artifacts on the
host. Set `JMETER_MCP_ALLOWED_HOSTS` and the opt-in caps
(`JMETER_MCP_MAX_THREADS`, `JMETER_MCP_MAX_DURATION_SEC`,
`JMETER_MCP_MAX_CONCURRENT_RUNS`) via `-e` for unattended operation.

## Distributed pilot

This deployment runs one durable coordinator and any number of outbound-only
JMeter workers. Workers do not publish an inbound port; port `9100` is only
exposed on the Docker network for optional Prometheus scraping.

## Start

```bash
cp deploy/credentials.example.json deploy/credentials.json
# Replace both example secrets in deploy/credentials.json.
export WORKER_POOL_SECRET='same-value-as-worker-*-secret'
docker compose -f deploy/compose.yaml up -d --build --scale worker=3
```

The `worker-*` principal is a bearer credential pool for dynamic container
hostnames. Compose sets `JMETER_WORKER_ID_PREFIX=worker-`, so each replica
registers as `worker-<container-hostname>` and matches the pool pattern.
This pool authenticates membership, not unique worker identity: a compromised
pool member could present another `worker-*` ID. Use mTLS with exact
certificate identities when worker-to-worker isolation matters.

MCP clients outside the network use `http://localhost:8090` and the `mcp`
submitter credential. The coordinator owns SQLite and filesystem artifact
volumes; workers only keep an isolated temporary workdir inside the container.

## Worker isolation

The worker image runs as UID 10001, and `compose.yaml` additionally enforces:

- `read_only: true` rootfs; `/work`, `/tmp` and the container home are small
  `tmpfs` mounts.
- `cap_drop: [ALL]` and `no-new-privileges:true`, plus a `pids_limit`.
- No inbound port except the optional metrics endpoint on the Docker network.

This is the OS-level layer behind the JMX policy. The policy still rejects
JSR223/BeanShell/OSProcess/IfController JavaScript and other code-execution
constructs, but it is not a sandbox: keep the worker image patched, use a
seccomp profile appropriate for JRE+JMeter, and enforce network egress so a
worker can only reach the coordinator and the SUT under test. Do not mount the
Docker socket, host home, SSH keys or cloud credentials into a worker.

## Resource rule

Each worker slot starts one JMeter JVM. Keep `WORKER_SLOTS` within the CPU and
memory limit of the container. Set `COORDINATOR_GLOBAL_QUOTA` at or below the
sum of slots when you want a hard cap on active JVMs; jobs beyond the cap remain
queued.

For shared artifacts across coordinator replicas, switch the coordinator to
the existing S3-compatible backend instead of the local artifact volume. This
compose file intentionally keeps one coordinator because SQLite remains
single-writer.
