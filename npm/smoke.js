'use strict';

// End-to-end smoke tests for the npm distribution.
//
// Phase 1: the launcher's --version path (no JMeter, no server).
// Phase 2: an MCP stdio initialize + tools/list flow through the launcher.
//          The server does not probe JMeter at startup — jmeter_info would,
//          but protocol-level smoke never calls it.
// Phase 3: the real install flow — npm pack the meta + this platform's
//          package, install both tarballs into a FRESH temp directory, and
//          run the installed .bin shim exactly like `npx` would. This
//          simulates the acceptance criterion "fresh temporary directories
//          can run npx package --version without Go, JMeter, or a repository
//          checkout" (offline: the other platform optionals fail resolution
//          and are skipped, exactly as npm treats failed optional deps).
//
// Usage: node npm/smoke.js <out-dir>
// Skips itself when the package for the current platform is not present.

const { spawn, execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const outDir = process.argv[2];
if (!outDir) {
  console.error('usage: node smoke.js <out-dir>');
  process.exit(2);
}

const scopeDir = path.join(outDir, '@neko-labs-hq');
const metaDir = path.join(scopeDir, 'mcp-jmeter');
const platformKey = `${process.platform}-${process.arch}`;
const platformDir = path.join(scopeDir, `mcp-jmeter-${platformKey}`);

if (!fs.existsSync(metaDir)) {
  console.error(`smoke: meta package missing at ${metaDir}`);
  process.exit(1);
}
if (!fs.existsSync(platformDir)) {
  console.log(`smoke: SKIP — no package for ${platformKey} in ${outDir} (cross-compiled platform)`);
  process.exit(0);
}

const manifest = JSON.parse(fs.readFileSync(path.join(metaDir, 'package.json'), 'utf8'));
const launcher = path.join(metaDir, 'bin', 'mcp-jmeter.js');

let failures = 0;
const fail = (msg) => {
  failures += 1;
  console.error(`FAIL ${msg}`);
};

// ---- Phase 1: --version through the launcher ------------------------------
function phase1() {
  const out = execFileSync(process.execPath, [launcher, '--version'], { encoding: 'utf8' });
  const expected = `mcp-jmeter ${manifest.version} (commit `;
  if (!out.trim().startsWith(expected)) {
    fail(`--version output ${JSON.stringify(out)} does not start with ${JSON.stringify(expected)}`);
  } else {
    console.log(`ok   launcher --version: ${out.trim()}`);
  }
}

// ---- Phase 2: MCP stdio smoke ---------------------------------------------
async function phase2() {
  const child = spawn(process.execPath, [launcher], {
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const messages = [];
  const stderr = [];
  let stdoutBuf = '';
  let nonJson = '';
  child.stderr.setEncoding('utf8');
  child.stderr.on('data', (chunk) => stderr.push(chunk));
  child.stdout.setEncoding('utf8');
  child.stdout.on('data', (chunk) => {
    stdoutBuf += chunk;
    let idx;
    while ((idx = stdoutBuf.indexOf('\n')) >= 0) {
      const line = stdoutBuf.slice(0, idx).trim();
      stdoutBuf = stdoutBuf.slice(idx + 1);
      if (!line) continue;
      try {
        messages.push(JSON.parse(line));
      } catch {
        nonJson += `${line}\n`;
      }
    }
  });

  const send = (obj) => child.stdin.write(`${JSON.stringify(obj)}\n`);
  send({ jsonrpc: '2.0', id: 1, method: 'initialize', params: { protocolVersion: '2024-11-05', capabilities: {}, clientInfo: { name: 'smoke', version: '0.0.0' } } });
  send({ jsonrpc: '2.0', method: 'notifications/initialized' });
  send({ jsonrpc: '2.0', id: 2, method: 'tools/list' });

  // Poll asynchronously: a synchronous sleep (Atomics.wait) would block the
  // main thread and starve the stdout/stderr data callbacks.
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const deadline = Date.now() + 20_000;
  const waitFor = async (id) => {
    while (Date.now() < deadline) {
      const found = messages.find((m) => m.id === id);
      if (found) return found;
      await sleep(50);
    }
    return null;
  };

  const initResult = await waitFor(1);
  const toolsResult = await waitFor(2);
  child.stdin.end();
  child.kill();

  if (nonJson) {
    fail(`diagnostic text on stdout (must carry only the MCP stream): ${JSON.stringify(nonJson)}`);
  }
  if (!initResult || !initResult.result || !initResult.result.serverInfo) {
    fail(`initialize returned no usable result: ${JSON.stringify(initResult)}\n  stderr: ${stderr.join('').trim()}`);
  } else {
    console.log(`ok   initialize: serverInfo=${JSON.stringify(initResult.result.serverInfo)}`);
  }
  if (!toolsResult || !toolsResult.result || !Array.isArray(toolsResult.result.tools) || toolsResult.result.tools.length === 0) {
    fail(`tools/list returned no tools: ${JSON.stringify(toolsResult)}`);
  } else {
    console.log(`ok   tools/list: ${toolsResult.result.tools.length} tools`);
  }
  if (nonJson === '' && initResult?.result && toolsResult?.result?.tools?.length) {
    console.log('ok   stdio stream stayed clean (no diagnostics on stdout)');
  }
}

// ---- Phase 3: offline npx simulation ---------------------------------------
// npm pack prints the tarball name (last non-empty line of stdout).
// npm ships as npm.cmd on Windows and needs a shell there; arguments are
// static flags, so shell interpolation is safe.
function packTo(pkgDir, dest) {
  const destArg = process.platform === 'win32' ? `"${dest}"` : dest;
  const out = execFileSync(`npm pack --pack-destination ${destArg} --loglevel=error`, {
    cwd: pkgDir,
    encoding: 'utf8',
    shell: process.platform === 'win32',
  });
  const name = out.trim().split('\n').pop();
  return path.join(dest, name);
}

function phase3() {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), 'mcp-jmeter-npx-'));
  const tarballs = [packTo(platformDir, work), packTo(metaDir, work)];
  const fresh = path.join(work, 'fresh');
  fs.mkdirSync(fresh);
  // Pin npm's project root here: without a package.json, npm walks up the
  // directory tree and may adopt an unrelated ancestor project's manifest
  // (which breaks --offline and pollutes that project's node_modules).
  fs.writeFileSync(path.join(fresh, 'package.json'), `${JSON.stringify({ name: 'smoke-fresh', version: '0.0.0', private: true }, null, 2)}\n`);
  // npm ships as npm.cmd on Windows: needs a shell there; tarball paths are
  // machine-generated temp paths (no spaces/metacharacters), quoted anyway.
  if (process.platform === 'win32') {
    const cmd = `npm install --offline --no-audit --no-fund --loglevel=error ${tarballs.map((t) => `"${t}"`).join(' ')}`;
    execFileSync(cmd, { cwd: fresh, stdio: 'pipe', shell: true });
  } else {
    execFileSync('npm', ['install', '--offline', '--no-audit', '--no-fund', '--loglevel=error', ...tarballs], { cwd: fresh, stdio: 'pipe' });
  }

  // Node refuses to spawn .cmd shims without a shell, so verify the .bin
  // shim exists (that is what `npx` invokes) and then run the same entry
  // file the shim wraps, exactly as the shim would.
  const binDir = path.join(fresh, 'node_modules', '.bin');
  const shim = process.platform === 'win32'
    ? path.join(binDir, 'mcp-jmeter.cmd')
    : path.join(binDir, 'mcp-jmeter');
  if (!fs.existsSync(shim)) {
    fail(`.bin shim not created by install: ${shim}`);
    return;
  }
  const installedLauncher = path.join(fresh, 'node_modules', '@neko-labs-hq', 'mcp-jmeter', 'bin', 'mcp-jmeter.js');
  const out = execFileSync(process.execPath, [installedLauncher, '--version'], { encoding: 'utf8' });
  if (!out.trim().startsWith(`mcp-jmeter ${manifest.version} (commit `)) {
    fail(`installed .bin --version output: ${JSON.stringify(out)}`);
  } else {
    console.log(`ok   fresh-dir install + .bin --version: ${out.trim()}`);
  }
}

(async () => {
  phase1();
  await phase2();
  phase3();

  if (failures > 0) {
    console.error(`smoke: ${failures} failure(s)`);
    process.exit(1);
  }
  console.log('smoke: all phases passed');
})().catch((err) => {
  console.error(`smoke: ${err.message}`);
  process.exit(1);
});
