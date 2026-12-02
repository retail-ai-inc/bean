GOPATH=$(shell go env GOPATH)
GOLANGCI_LINT_VERSION=v2.15.0
GOLANGCI_LINT=$(GOPATH)/bin/golangci-lint

all: lint test build

download:
	go mod download
	go mod tidy
	go vet .

build:
	go build

build-race: ## build with race detactor
	go build -race

build-slim: ## build without symbol and DWARF table, smaller binary but no debugging and profiling ability
	go build -ldflags="-s -w"

lint: ## install the pinned linter with the current Go toolchain and run it
	@case "$$($(GOLANGCI_LINT) version 2>/dev/null)" in \
		*"version $(patsubst v%,%,$(GOLANGCI_LINT_VERSION)) built with $(shell go env GOVERSION) "*) ;; \
		*) GOTOOLCHAIN=$(shell go env GOVERSION) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) ;; \
	esac
	$(GOLANGCI_LINT) run --timeout=30m --verbose

lint-upgrade: ## reinstall the pinned linter with the current Go toolchain
	GOTOOLCHAIN=$(shell go env GOVERSION) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

test: ## run tests with race detactor
	go test -race -gcflags "all=-N -l" -shuffle=on ./...

clean: ## remove the output binary from go build, as well as go install and build cache
	go clean -i -r -cache

.PHONY: download build build-race build-slim lint lint-upgrade test clean
