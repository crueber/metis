SHELL := /bin/bash
.DEFAULT_GOAL := help

GO ?= go
GOFMT ?= gofmt
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)

.PHONY: help dev dev-server fmt fmt-check lint test test-slow bench assets build build-server build-desktop docker-build docker-up docker-down package check repo-check release publish

help: ## List every target
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

dev: ## Run Wails v3 standalone desktop app
	@echo "==> Running Metis standalone desktop (cmd/metis-desktop)"
	$(GO) run ./cmd/metis-desktop

dev-server: ## Run sharing server with dev mode and console mailer
	@echo "==> Running Metis sharing server in dev mode"
	METIS_DEV=1 METIS_MAILER=console $(GO) run ./cmd/metis serve

fmt: ## Format Go source files
	@echo "==> Formatting Go code"
	$(GOFMT) -w .

fmt-check: ## Fail if Go source files are not formatted
	@echo "==> Checking Go formatting"
	@unformatted="$$($(GOFMT) -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "Formatting errors found:"; \
		$(GOFMT) -d .; \
		exit 1; \
	fi

lint: ## Run go vet and staticcheck (if installed)
	@echo "==> Running linters"
	$(GO) vet ./...
	@if staticcheck -version >/dev/null 2>&1; then \
		staticcheck ./...; \
	fi

test: ## Run unit and integration tests
	@echo "==> Running tests"
	$(GO) test ./...

test-slow: ## Run full test suite with race detector
	@echo "==> Running race tests"
	mkdir -p reports
	$(GO) test -race -count=1 ./...

bench: ## Run benchmarks
	@echo "==> Running benchmarks"
	mkdir -p reports
	$(GO) test -run=^$$ -bench=. -benchmem ./...

assets: ## Minify vanilla JS from web/src into embedded web/static
	@echo "==> Minifying JS assets (web/src -> web/static)"
	$(GO) run ./scripts/minify_js.go

assets-check: ## Verify web/static minified JS matches web/src
	@echo "==> Checking JS asset freshness"
	$(GO) run ./scripts/minify_js.go -check

build: build-server build-desktop ## Build server and desktop binaries

build-server: ## Build static sharing server binary (CGO_ENABLED=0)
	@echo "==> Building static server binary (dist/metis)"
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o dist/metis ./cmd/metis

build-desktop: ## Build Wails v3 standalone desktop binary
	@echo "==> Building desktop binary (dist/metis-desktop)"
	mkdir -p dist
	$(GO) build -trimpath -ldflags="$(LDFLAGS)" -o dist/metis-desktop ./cmd/metis-desktop

docker-build: ## Build Metis container image
	@echo "==> Building Docker image"
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t git.packden.us/crueber/metis:latest .

docker-up: ## Start Docker Compose sharing server stack
	@echo "==> Starting Docker Compose stack"
	docker compose up -d

docker-down: ## Stop Docker Compose sharing server stack
	@echo "==> Stopping Docker Compose stack"
	docker compose down

package: ## Package distribution archives and Linux packages
	@echo "==> Packaging distribution bundles"
	@bash scripts/release.sh

check: fmt-check assets-check lint test repo-check ## Gate: format, assets, lint, tests, repository check

repo-check: ## Verify repository baseline, workflows, and dependency licenses
	@bash scripts/check-repo.sh

release: ## Build release archives, packages, and SHA256SUMS
	@echo "==> Building release artifacts"
	@bash scripts/release.sh

publish: ## Dispatch GitHub mirror publish workflow from Forgejo
	@echo "==> Dispatching publish-github workflow on Forgejo"
	@command -v tea >/dev/null 2>&1 || { echo "ERROR: tea CLI is required for publish"; exit 1; }
	@tea actions workflows dispatch publish-github.yml --ref main
