MODULE  := github.com/austinellingwood/simcap-telemetry
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -ldflags "-X $(MODULE)/internal/version.Version=$(VERSION)"

.PHONY: all build build-relay build-server build-replay test vet clean release snapshot

all: build

build: build-relay build-server build-replay

build-relay:
	go build $(LDFLAGS) -o bin/simcap-relay ./cmd/relay

build-server:
	go build $(LDFLAGS) -o bin/simcap-server ./cmd/server

build-replay:
	go build $(LDFLAGS) -o bin/simcap-replay ./cmd/replay

# Local cross-compile of the two deployment binaries: relay runs on the
# Windows sim PC, server on the macOS box. Published releases go through
# goreleaser instead (tag v* -> GitHub Actions -> GitHub Releases).
release:
	GOOS=windows GOARCH=amd64 go build $(LDFLAGS) -o bin/windows-amd64/simcap-relay.exe ./cmd/relay
	GOOS=darwin GOARCH=arm64 go build $(LDFLAGS) -o bin/darwin-arm64/simcap-server ./cmd/server

# Dry-run of the published release: builds every platform into dist/
# without tagging or uploading anything.
snapshot:
	goreleaser release --snapshot --clean

test:
	go test ./...

vet:
	go vet ./...

clean:
	rm -rf bin
