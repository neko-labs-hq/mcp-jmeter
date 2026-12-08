#!/usr/bin/env bash
# Assembles the npm distribution packages from scripts/release.sh output.
#
# Usage: npm/build-packages.sh <binaries-root> <version> <out-dir> [platform,...]
#
# <binaries-root> is the release directory (default dist/release) containing
# flat binaries named mcp-jmeter-<os>-<arch>[.exe] as produced by
# scripts/release.sh.
# <platform> is an optional comma-separated allow-list (e.g. "darwin-arm64")
# so per-OS CI jobs can assemble only the packages they built natively.
#
# Output: <out-dir>/@neko-labs-hq/{mcp-jmeter,mcp-jmeter-<platform>} package trees,
# ready for `npm publish`. Runs `npm pack --dry-run` content checks at the
# end via npm/check-pack.js.
set -euo pipefail

if [ $# -lt 3 ]; then
  echo "usage: $0 <binaries-root> <version> <out-dir> [platform,...]" >&2
  exit 2
fi

BINARIES_ROOT="$1"
VERSION="$2"
OUT_DIR="$3"
ONLY="${4:-}"

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
NPM_DIR="$REPO_ROOT/npm"
SCOPE_DIR="$OUT_DIR/@neko-labs-hq"
mkdir -p "$SCOPE_DIR"

# platform key : npm os : npm cpu : shipped bin name : release.sh artifact
PLATFORMS=(
  "linux-x64|linux|x64|mcp-jmeter|mcp-jmeter-linux-amd64"
  "linux-arm64|linux|arm64|mcp-jmeter|mcp-jmeter-linux-arm64"
  "darwin-x64|darwin|x64|mcp-jmeter|mcp-jmeter-darwin-amd64"
  "darwin-arm64|darwin|arm64|mcp-jmeter|mcp-jmeter-darwin-arm64"
  "win32-x64|win32|x64|mcp-jmeter.exe|mcp-jmeter-windows-amd64.exe"
)

render() { # render <template> <out-file> [var=value ...]
  local tmpl="$1" out="$2"
  shift 2
  if [ $# -eq 0 ]; then
    cp "$tmpl" "$out"
    return
  fi
  local args=()
  for kv in "$@"; do
    args+=( -e "s|{{${kv%%=*}}}|${kv#*=}|g" )
  done
  sed "${args[@]}" "$tmpl" > "$out"
}

built=()
for spec in "${PLATFORMS[@]}"; do
  IFS='|' read -r platform os cpu bin_name artifact <<<"$spec"
  if [ -n "$ONLY" ] && [[ ",$ONLY," != *",${platform},"* ]]; then
    continue
  fi

  match="$BINARIES_ROOT/$artifact"
  if [ ! -f "$match" ]; then
    echo "skip ${platform}: no artifact $artifact under ${BINARIES_ROOT}" >&2
    continue
  fi

  pkg_dir="$SCOPE_DIR/mcp-jmeter-${platform}"
  bin_dir="$pkg_dir/bin"
  mkdir -p "$bin_dir"
  cp "$match" "$bin_dir/$bin_name"
  chmod 755 "$bin_dir/$bin_name"

  # sha256sum is absent on macOS runners; shasum -a 256 is the fallback.
  checksum="$( { sha256sum "$bin_dir/$bin_name" 2>/dev/null || shasum -a 256 "$bin_dir/$bin_name"; } | awk '{print $1}' )"

  render "$NPM_DIR/platform-package.json" "$pkg_dir/package.json" \
    "PLATFORM=${platform}" "OS=${os}" "CPU=${cpu}" \
    "BIN_NAME=${bin_name}" "CHECKSUM=${checksum}" "VERSION=${VERSION}"
  render "$NPM_DIR/platform-README.md" "$pkg_dir/README.md" \
    "PLATFORM=${platform}" "OS=${os}" "CPU=${cpu}" \
    "BIN_NAME=${bin_name}" "CHECKSUM=${checksum}" "VERSION=${VERSION}"
  cp "$REPO_ROOT/LICENSE" "$pkg_dir/LICENSE"
  built+=("$platform")
  echo "built platform package: mcp-jmeter-${platform} (sha256 ${checksum:0:12}...)"
done

# Full assembly (no ONLY) requires every platform, so the meta-package is
# never published with a missing optional dependency. NPM_FORCE_META=1 opts
# in to a meta-package for PARTIAL dists — used only by platform-specific CI
# smoke jobs; such dists are job-local and never reach npm publish.
if [ -z "$ONLY" ]; then
  expected=5
  if [ "${#built[@]}" -ne "$expected" ]; then
    echo "ERROR: expected ${expected} platform packages, built ${#built[@]}: ${built[*]:-none}" >&2
    exit 1
  fi
fi

if [ -z "$ONLY" ] || [ "${NPM_FORCE_META:-}" = "1" ]; then
  # Directory names follow the package basenames (mcp-jmeter,
  # mcp-jmeter-<platform>): the flat scope layout then mirrors a real
  # node_modules/@neko-labs-hq install, so the launcher's sibling fallback
  # resolves during smoke tests.
  meta_dir="$SCOPE_DIR/mcp-jmeter"
  mkdir -p "$meta_dir/bin"
  cp "$NPM_DIR/bin/mcp-jmeter.js" "$meta_dir/bin/mcp-jmeter.js"
  chmod 755 "$meta_dir/bin/mcp-jmeter.js"
  render "$NPM_DIR/meta-package.json" "$meta_dir/package.json" "VERSION=${VERSION}"
  render "$NPM_DIR/meta-README.md" "$meta_dir/README.md"
  cp "$REPO_ROOT/LICENSE" "$meta_dir/LICENSE"
  echo "built meta package: mcp-jmeter"
fi

node "$NPM_DIR/check-pack.js" "$OUT_DIR" "$ONLY"
