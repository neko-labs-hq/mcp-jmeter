# @neko-labs-hq/mcp-jmeter-{{PLATFORM}}

Native `{{BIN_NAME}}` binary ({{OS}}/{{CPU}}) for
[@neko-labs-hq/mcp-jmeter](https://www.npmjs.com/package/@neko-labs-hq/mcp-jmeter), the MCP server
for Apache JMeter. This package is installed automatically as an optional dependency of the
meta-package — install that one instead unless npm skipped this platform package.

- Binary checksum: `sha256:{{CHECKSUM}}` (also recorded in this package's `package.json`)
- License: [MIT](LICENSE)
- Source / corresponding source: https://github.com/neko-labs-hq/mcp-jmeter
  (tag `v{{VERSION}}`)

The binary is only the MCP/orchestration layer — test execution still needs a
JRE 17+ and Apache JMeter 5.6.3 on the host (`JMETER_HOME`/`JMETER_BIN`), or the
all-in-one Docker image.
