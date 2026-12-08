#!/usr/bin/env bash
# release.sh — quality checks and multi-platform binary packaging.
#
#   ./scripts/release.sh            # verify + build into dist/release/
#   ./scripts/release.sh verify     # run fmt/vet/test checks only
#   ./scripts/release.sh build      # build binaries and checksums only
#
# Requires Go >= 1.25 (matching go.mod).
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}"
DATE="${DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}"
OUT="dist/release"
PKG="./cmd/mcp-jmeter"

verify() {
    echo "== gofmt =="
    local bad
    bad=$(gofmt -l .)
    if [ -n "$bad" ]; then
        echo "Not formatted:"; echo "$bad"; exit 1
    fi
    echo "== go vet =="
    go vet ./...
    echo "== go test =="
    go test ./...
}

build() {
    mkdir -p "$OUT"
    # (goos, goarch, binary filename)
    local targets=(
        "windows amd64 mcp-jmeter-windows-amd64.exe"
        "windows arm64 mcp-jmeter-windows-arm64.exe"
        "linux   amd64 mcp-jmeter-linux-amd64"
        "linux   arm64 mcp-jmeter-linux-arm64"
        "darwin  amd64 mcp-jmeter-darwin-amd64"
        "darwin  arm64 mcp-jmeter-darwin-arm64"
    )
    for t in "${targets[@]}"; do
        # shellcheck disable=SC2086
        set -- $t
        echo "== build $1/$2 -> $OUT/$3 =="
        CGO_ENABLED=0 GOOS="$1" GOARCH="$2" \
            go build -trimpath -ldflags "$LDFLAGS" -o "$OUT/$3" "$PKG"
    done
    echo "== checksums =="
    (cd "$OUT" && sha256sum mcp-jmeter-* > SHA256SUMS.txt && cat SHA256SUMS.txt)
    echo "$VERSION" > "$OUT/VERSION.txt"
    cat > "$OUT/BUILD.txt" <<EOF
version=$VERSION
commit=$COMMIT
date=$DATE
EOF
    echo "== done: $OUT =="
}

case "${1:-all}" in
    verify) verify ;;
    build)  build ;;
    all)    verify; build ;;
    *)      echo "usage: $0 [verify|build|all]"; exit 2 ;;
esac
