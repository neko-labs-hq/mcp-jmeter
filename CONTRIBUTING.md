# Contributing

Thanks for your interest. `mcp-jmeter` is an MCP server for Apache JMeter —
Go (`cmd/mcp-jmeter` + `internal/`) owns MCP handling, JMX generation,
subprocesses, JTL parsing, and distributed coordination; JMeter remains the
execution engine.

## Environment requirements

- **Go 1.25+** (exact version in `go.mod`).
- **JMeter 5.6.3** recommended — set `JMETER_HOME` or `JMETER_BIN`. Several
  e2e tests skip automatically when JMeter is missing.

The repo is fully migrated to Go: no Python runtime, oracle, or pytest suite
remains. Compatibility with the original Python behavior is frozen in the
canonical fixtures `tests/golden/` — see `docs/api-contract.md`.

## Build & test

```bash
gofmt -w .          # format before committing — CI requires clean
go vet ./...
go build ./...
go test -p 1 ./... -count=1   # -p 1: the suite spawns real JVMs,
                              # avoids exceeding the paging file on small machines
go test -race ./internal/distributed ./internal/jmxpolicy ./internal/server ./internal/runner
GOOS=linux GOARCH=amd64 go build ./...
GOOS=windows GOARCH=amd64 go build ./...
```

Tests needing real JMeter: `go test ./tests -run 'TestE2ERealJMeter|TestClientE2E'`.
Fixture-parity tests: `go test ./tests -run 'Parity|Fixture'`.

## Conventions

- Tool/field contract and package layout conventions: `docs/api-contract.md`;
  `VERIFICATION.md` records the basis for each constant.
- **Keep the frozen contract**: field names, defaults, JMeter typos
  (`Asserion.test_strings`), enum ordinals, error messages — golden fixtures
  are the source of truth; do not "improve" output. `round()` = half-to-even
  (`math.RoundToEven`).
- Never log to stdout (stdout is the MCP protocol) — log to stderr.
- Do not change public APIs/wire protocol unless necessary; every behavior
  change needs a test proving it.

## Security — mandatory

- **Never commit secrets**: tokens, credentials, private keys, `.env`,
  `deploy/credentials.json`. `.gitignore` already blocks common patterns —
  do not bypass with `git add -f`.
- **Never commit run artifacts**: `*.jtl`, `*.log`, `jmeter_workspace/`,
  build binaries, `hs_err_pid*.log`, runtime databases.
- **No personal machine paths** in docs/config — use placeholders or generic
  paths.
- JMX/JTL are plaintext — fixtures containing literal credentials will be
  rejected in review.
- If you find a vulnerability, follow `SECURITY.md` — do not open a public
  issue.

## Release packaging

Multi-platform binaries + checksums: `./scripts/release.sh` →
`dist/release/` (see the script header). npm packages
(`@neko-labs-hq/mcp-jmeter` meta + 5 platform packages) assemble from that output:

```bash
npm/build-packages.sh dist/release <version> npm-dist   # assemble + check-pack.js
node npm/smoke.js npm-dist                              # launcher + stdio + npx smoke
```

`build-packages.sh` accepts a platform allow-list as the 4th argument for
per-OS CI; publish the meta-package last. Version/tag/publish-order details:
[`npm/README.md`](npm/README.md).

## Pull requests

- Clean `gofmt`, `go vet`, `go build`; `go test -p 1 ./...` passes on your
  machine.
- Describe clearly: what behavior changed, whether contract/fixtures are
  affected, which tests prove it (including fault-injection/race tests when
  touching process lifecycle).
- Distributed/process changes need kill-boundary tests, not just happy paths.
