# golangci-lint is pinned here and nowhere else: CI runs `make lint`.
# It is built from source with the toolchain go.mod selects, because a
# golangci-lint built with an older Go refuses to lint a newer module.
GOLANGCI_LINT_VERSION := v2.15.0

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BINARY  := bin/papercuts-mcp

.PHONY: build test test-integration lint fmt

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o $(BINARY) ./cmd/papercuts-mcp

# Unit tests only; needs no Docker.
test:
	go test ./...

# Integration tests (the integration build tag): need a reachable Docker
# daemon and fail without one. -count=1 bypasses the test cache, so every run
# starts the container; the timeout fits inside CI's 20-minute job.
test-integration:
	go test -count=1 -timeout 15m -tags integration ./...

lint:
	GOTOOLCHAIN=$$(go env GOVERSION) go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

fmt:
	gofmt -w .
