GOPATH=$(shell go env GOPATH)
GOLANGCI_LINT_VERSION=v2.15.0
GOLANGCI_LINT=$(GOPATH)/bin/golangci-lint

all: lint test build

build:
	go build -buildvcs=false ./cmd/bean

build-race: ## build with race detactor
	go build -buildvcs=false -race ./cmd/bean

build-slim: ## build without symbol and DWARF table, smaller binary but no debugging and profiling ability
	go build -buildvcs=false -ldflags="-s -w" ./cmd/bean

install: ## install the binary to $GOPATH/bin
	go install ./cmd/bean

lint: ## install the pinned linter with the current Go toolchain and run it
	@case "$$($(GOLANGCI_LINT) version 2>/dev/null)" in \
		*"version $(patsubst v%,%,$(GOLANGCI_LINT_VERSION)) built with $(shell go env GOVERSION) "*) ;; \
		*) GOTOOLCHAIN=$(shell go env GOVERSION) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) ;; \
	esac
	$(GOLANGCI_LINT) run --timeout=180s

vet-field: ## Field Alignment
ifeq (,$(wildcard $(GOPATH)/bin/fieldalignment))
	go install golang.org/x/tools/go/analysis/passes/fieldalignment/cmd/fieldalignment@latest
	go vet -vettool=$(GOPATH)/bin/fieldalignment ./...
else
	go vet -vettool=$(GOPATH)/bin/fieldalignment ./...
endif

vet-field-fix: ##If fixed, the annotation for struct fields will be removed
ifeq (,$(wildcard $(GOPATH)/bin/fieldalignment))
	go install golang.org/x/tools/go/analysis/passes/fieldalignment/cmd/fieldalignment@latest
	$(GOPATH)/bin/fieldalignment -fix ./... || exit 0
else
	$(GOPATH)/bin/fieldalignment -fix ./... || exit 0
endif

test: ## run tests with race detactor
	go test -race -gcflags "all=-N -l" -shuffle=on ./...

clean: ## remove the output binary from go build, as well as go install and build cache
	go clean -i -r -cache

.PHONY: build build-race build-slim lint test clean

