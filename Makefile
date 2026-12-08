# Makefile for mcp-jmeter. On Windows without make, invoke
# scripts/release.sh directly via Git Bash.

.PHONY: all verify build test vet fmt clean release

all: verify build

verify:
	./scripts/release.sh verify

build:
	./scripts/release.sh build

release: verify build

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

clean:
	rm -rf dist/release bin
