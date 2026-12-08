#!/usr/bin/env node
'use strict';

// Launcher for the @neko-labs-hq/mcp-jmeter npm meta-package.
//
// Resolves the platform-specific binary package, then execs the native
// mcp-jmeter binary with all arguments forwarded and stdio passed through.
// Diagnostics MUST go to stderr only: stdout carries the MCP stdio stream.

const { spawn } = require('node:child_process');
const path = require('node:path');
const fs = require('node:fs');

// process.platform-process.arch -> npm package carrying that native binary.
const PLATFORM_PACKAGES = {
  'linux-x64': '@neko-labs-hq/mcp-jmeter-linux-x64',
  'linux-arm64': '@neko-labs-hq/mcp-jmeter-linux-arm64',
  'darwin-x64': '@neko-labs-hq/mcp-jmeter-darwin-x64',
  'darwin-arm64': '@neko-labs-hq/mcp-jmeter-darwin-arm64',
  'win32-x64': '@neko-labs-hq/mcp-jmeter-win32-x64',
};

const BIN_NAME = process.platform === 'win32' ? 'mcp-jmeter.exe' : 'mcp-jmeter';

const platformKey = `${process.platform}-${process.arch}`;
const packageName = PLATFORM_PACKAGES[platformKey];

if (!packageName) {
  console.error(
    `mcp-jmeter does not ship a native binary for ${platformKey}.` +
      `\nSupported platforms: ${Object.keys(PLATFORM_PACKAGES).join(', ')}.` +
      `\nFor other platforms, build from source or use the all-in-one Docker` +
      `\nimage: https://github.com/neko-labs-hq/mcp-jmeter#readme`,
  );
  process.exit(1);
}

// Resolve the platform package directory. Normal npm installs place the
// platform package under a node_modules ancestor of this file; the flat
// scope layout (@neko-labs-hq/mcp-jmeter next to @neko-labs-hq/mcp-jmeter-<plat>,
// as assembled by npm/build-packages.sh) is supported as a fallback.
function resolvePackageDir(name) {
  try {
    return path.dirname(require.resolve(`${name}/package.json`, { paths: [__dirname, ...module.paths] }));
  } catch {
    // ../.. strips <pkg>/bin, leaving the scope directory; re-add the bare
    // package name (name carries the scope prefix, so use its basename).
    const sibling = path.resolve(__dirname, '..', '..', path.basename(name));
    if (fs.existsSync(path.join(sibling, 'package.json'))) {
      return sibling;
    }
    throw new Error(`cannot resolve ${name} from ${__dirname}`);
  }
}

let binaryPath;
try {
  const packageDir = resolvePackageDir(packageName);
  binaryPath = path.join(packageDir, 'bin', BIN_NAME);
  if (!fs.existsSync(binaryPath)) {
    throw new Error(`${BIN_NAME} is missing from ${packageName}`);
  }
} catch (err) {
  console.error(
    `Failed to load the native binary package ${packageName}.` +
      `\nInstall it explicitly with: npm install ${packageName}` +
      `\n(${err.message})`,
  );
  process.exit(1);
}

// All CLI arguments are forwarded verbatim.
const child = spawn(binaryPath, process.argv.slice(2), {
  stdio: [process.stdin, process.stdout, process.stderr],
});

// Forward termination signals to the child where the platform permits.
for (const signal of ['SIGINT', 'SIGTERM', 'SIGHUP', 'SIGBREAK']) {
  try {
    process.on(signal, () => {
      try {
        child.kill(signal);
      } catch {
        // Signal delivery not supported for this child on this platform.
      }
    });
  } catch {
    // Signal does not exist on this platform.
  }
}

child.on('error', (err) => {
  console.error(`Failed to start ${binaryPath}: ${err.message}`);
  process.exit(1);
});

child.on('exit', (code) => {
  process.exit(code === null ? 1 : code);
});
