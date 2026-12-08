# npm distribution

Publishes `@neko-labs-hq/mcp-jmeter` — a meta-package with a Node launcher
(`bin/mcp-jmeter.js`) plus five optional platform packages that carry the
native `mcp-jmeter` binary.

```
npm/build-packages.sh dist/release <version> npm-dist   # assemble + check
node npm/smoke.js npm-dist                              # launcher + stdio + npx smoke
```

`build-packages.sh` consumes the flat binaries from `scripts/release.sh`
(`mcp-jmeter-<os>-<arch>[.exe]`). Pass a comma-separated platform allow-list
as the 4th argument for per-OS CI jobs that only built their own platform;
in that mode set `NPM_FORCE_META=1` if the meta-package is also needed for a
job-local smoke (never publish a partial dist).

Publish order (meta last so its optional deps resolve):

```bash
npm publish npm-dist/@neko-labs-hq/mcp-jmeter-<platform> --access public  # x5
npm publish npm-dist/@neko-labs-hq/mcp-jmeter --access public
```

Version the release tag first — `check-pack.js` rejects a meta whose
`optionalDependencies` versions differ from its own.

The package is a thin binary wrapper: JMeter 5.6.3 + JRE 17 are still
required on the host for execution (`JMETER_HOME`/`JMETER_BIN`), or use the
all-in-one Docker image (`deploy/Dockerfile.mcp`).
