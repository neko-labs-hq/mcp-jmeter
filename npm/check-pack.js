'use strict';

// Content checks for the npm distribution packages.
//
// Runs `npm pack --dry-run --json` for every package under the given output
// directory and asserts the tarball contains EXACTLY the intended payload —
// no Go source tree, no secrets, no build caches, no unrelated artifacts.
//
// Usage: node npm/check-pack.js <out-dir> [platform,allow-list]

const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');

// npm ships as npm.cmd on Windows; spawning it requires a shell there.
// The arguments below are static flags, so shell interpolation is safe.
const NPM = 'npm';
const NPM_SHELL = process.platform === 'win32';

const outDir = process.argv[2];
if (!outDir) {
  console.error('usage: node check-pack.js <out-dir> [platform,allow-list]');
  process.exit(2);
}

const only = process.argv[3] ? process.argv[3].split(',') : null;

// Allowed payload per package kind. Nothing outside these lists may ship.
const PLATFORM_BIN = { 'linux-x64': 'mcp-jmeter', 'linux-arm64': 'mcp-jmeter', 'darwin-x64': 'mcp-jmeter', 'darwin-arm64': 'mcp-jmeter', 'win32-x64': 'mcp-jmeter.exe' };
const META_FILES = ['package.json', 'README.md', 'LICENSE', 'bin/mcp-jmeter.js'];
const FORBIDDEN = [/\.go$/, /(^|\/)\.git($|\/)/i, /(^|\/)\.env/, /node_modules/, /\.gocache|\.gopath|GOCACHE|GOPATH/i, /id_rsa|\.pem$|\.p12$|password|secret/i];

const scopeDir = path.join(outDir, '@neko-labs-hq');
if (!fs.existsSync(scopeDir)) {
  console.error(`ERROR: ${scopeDir} does not exist — run npm/build-packages.sh first`);
  process.exit(1);
}

const packages = fs
  .readdirSync(scopeDir)
  .filter((name) => !only || name === 'mcp-jmeter' || only.includes(name.slice('mcp-jmeter-'.length)));

let failures = 0;
const fail = (msg) => {
  failures += 1;
  console.error(`FAIL ${msg}`);
};

for (const name of packages) {
  const pkgDir = path.join(scopeDir, name);
  const manifest = JSON.parse(fs.readFileSync(path.join(pkgDir, 'package.json'), 'utf8'));
  const isMeta = name === 'mcp-jmeter';
  // Platform key comes from the package DIRECTORY name (mcp-jmeter-<platform>,
  // which is also the package basename). Package dirs are named after their
  // package basenames so the flat scope layout mirrors a real
  // node_modules/@neko-labs-hq install; the launcher's sibling fallback relies on
  // exactly that.
  const platform = isMeta ? null : name.slice('mcp-jmeter-'.length);

  const packed = JSON.parse(
    execFileSync(`${NPM} pack --dry-run --json`, { cwd: pkgDir, encoding: 'utf8', shell: NPM_SHELL }),
  );
  const files = packed[0].files.map((f) => f.path).sort();

  const expected = (isMeta
    ? META_FILES
    : ['package.json', 'README.md', 'LICENSE', `bin/${PLATFORM_BIN[platform]}`]
  ).sort();

  if (JSON.stringify(files) !== JSON.stringify(expected)) {
    fail(`${name}: tarball contents ${JSON.stringify(files)} != expected ${JSON.stringify(expected)}`);
  }

  for (const f of files) {
    for (const re of FORBIDDEN) {
      if (re.test(f)) {
        fail(`${name}: forbidden path in tarball: ${f} (matched ${re})`);
      }
    }
  }

  if (process.env.NPM_CHECK_STRICT === '1' && manifest.version.includes('SNAPSHOT')) {
    fail(`${name}: version ${manifest.version} looks like a snapshot`);
  }
  if (manifest.license !== 'MIT') {
    fail(`${name}: missing/invalid license field: ${manifest.license}`);
  }
  if (!manifest.repository || !manifest.repository.url.includes('github.com/neko-labs-hq/mcp-jmeter')) {
    fail(`${name}: repository/source link missing or wrong: ${JSON.stringify(manifest.repository)}`);
  }

  if (!isMeta) {
    if (manifest.os[0] !== platform.split('-')[0] || manifest.cpu[0] !== platform.split('-')[1]) {
      fail(`${name}: os/cpu fields ${manifest.os}/${manifest.cpu} don't match the platform name`);
    }
    if (!/^sha256:[0-9a-f]{64}$/.test(manifest.binary.checksum)) {
      fail(`${name}: bad binary checksum metadata: ${manifest.binary.checksum}`);
    }
    const binPath = path.join(pkgDir, 'bin', PLATFORM_BIN[platform]);
    const actual = require('node:crypto').createHash('sha256').update(fs.readFileSync(binPath)).digest('hex');
    if (`sha256:${actual}` !== manifest.binary.checksum) {
      fail(`${name}: checksum in manifest does not match the packed binary`);
    }
    // Executability bit survives packing (matters on unix).
    if (process.platform === 'win32' ? false : !(fs.statSync(binPath).mode & 0o111)) {
      fail(`${name}: binary is not executable`);
    }
  } else {
    for (const [dep, version] of Object.entries(manifest.optionalDependencies)) {
      // Dep names are @neko-labs-hq/mcp-jmeter-<platform>; strip the whole scoped prefix.
      const depPlatform = dep.slice('@neko-labs-hq/mcp-jmeter-'.length);
      if (version !== manifest.version) {
        fail(`${name}: optional dep ${dep}@${version} != package version ${manifest.version}`);
      }
      if (!depPlatform || !PLATFORM_BIN[depPlatform]) {
        fail(`${name}: unknown optional dependency ${dep}`);
      }
    }
  }

  if (failures === 0) {
    console.log(`ok   ${name} (${files.length} files)`);
  }
}

if (failures > 0) {
  console.error(`check-pack: ${failures} failure(s)`);
  process.exit(1);
}
console.log('check-pack: all package content checks passed');
