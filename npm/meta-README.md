# @neko-labs-hq/mcp-jmeter

[MCP (Model Context Protocol)](https://modelcontextprotocol.io) server for
[Apache JMeter](https://jmeter.apache.org): JMX test-plan generation, non-GUI
execution orchestration, JTL analysis, and distributed coordinator/worker
scheduling — written in Go.

This npm package installs the **native MCP binary** for your platform and
exposes it as the `mcp-jmeter` command. No Go toolchain and no repository
checkout are required to run the server itself.

> **JMeter is still required.** This package ships only the thin MCP/orchestration
> layer — Apache JMeter remains the load-testing engine. For test execution the
> host needs a JRE (17+) and JMeter 5.6.3 reachable via `JMETER_HOME` or
> `JMETER_BIN`. No local JMeter? Use the all-in-one Docker image instead
> (`ghcr.io/neko-labs-hq/mcp-jmeter`, JRE + JMeter + MCP in one image) — see
> the repository README.

## Usage

```bash
# Run without installing (full 23-tool surface)
npx @neko-labs-hq/mcp-jmeter

# Expose a smaller toolset to save client context tokens
npx @neko-labs-hq/mcp-jmeter --toolset=core     # 6 tools (includes import_test_plan)
npx @neko-labs-hq/mcp-jmeter --toolset=minimal  # 3 tools (jmeter_info, prepare_test_plan, run_test_suite)
npx @neko-labs-hq/mcp-jmeter --toolset=analysis # 9 read-only analysis tools

# Or install globally
npm install -g @neko-labs-hq/mcp-jmeter
mcp-jmeter
```

The launcher selects the binary package matching your platform
(`linux-x64`, `linux-arm64`, `darwin-x64`, `darwin-arm64`, `win32-x64`), forwards all CLI
arguments, passes stdin/stdout/stderr through unchanged, and returns the child's exit code.
Other platforms are intentionally unsupported; the launcher exits with an actionable message
instead of downloading a different architecture.

## Editor integration

Point your MCP client at the `mcp-jmeter` command (stdio transport). Set
`JMETER_BIN`/`JMETER_MCP_WORKDIR` in the client env so the server can find
JMeter and sandbox artifacts:

```json
{
  "mcpServers": {
    "jmeter": {
      "command": "npx",
      "args": ["-y", "@neko-labs-hq/mcp-jmeter"],
      "env": {
        "JMETER_BIN": "/opt/apache-jmeter-5.6.3/bin/jmeter",
        "JMETER_MCP_WORKDIR": "/tmp/jmeter-workspace",
        "JMETER_MCP_ALLOWED_HOSTS": ".staging.example.com"
      }
    }
  }
}
```

## Environment variables

| Variable | Meaning |
|---|---|
| `JMETER_HOME` | Apache JMeter install directory |
| `JMETER_BIN` | Or the launcher itself: `bin/jmeter` / `bin/jmeter.bat` |
| `JMETER_MCP_WORKDIR` | Working directory sandbox for JMX/JTL (default `./jmeter_workspace`) |
| `JMETER_MCP_ALLOWED_HOSTS` | Host allow-list for generated plans (fail-closed once set) |
| `JMETER_MCP_ALLOW_RUN` | `0` disables run/validate/report tools |
| `JMETER_MCP_MAX_THREADS` | Opt-in peak-thread cap for `create_test_plan` |
| `JMETER_MCP_MAX_DURATION_SEC` | Opt-in duration cap; unbounded plans are rejected |
| `JMETER_MCP_MAX_CONCURRENT_RUNS` | Opt-in cap on simultaneous JMeter JVMs |
| `JMETER_COORDINATOR_URL` | Enables distributed tools (`submit_test`/`get_status`/`cancel_test`) |

## License

[MIT](LICENSE)
