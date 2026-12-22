SHELL := /bin/bash
.DEFAULT_GOAL := help

GO ?= go
GOFMT ?= gofmt
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo v0.1.0-dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
RELEASE_SIGNING_PUBKEY ?=
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)$(if $(RELEASE_SIGNING_PUBKEY), -X git.packden.us/crueber/metis/internal/updater.DefaultReleasePubKey=$(RELEASE_SIGNING_PUBKEY),)
FUZZTIME ?= 10s

.PHONY: help dev dev-desktop dev-server fmt fmt-check lint test test-slow test-pg cover-check fuzz bench e2e security assets assets-check build build-server build-desktop docker-build docker-up docker-down package install-smoke check repo-check release publish verify-release

help: ## List every target
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

dev: ## Run Wails v3 standalone desktop app
	@echo "==> Running Metis standalone desktop (cmd/metis-desktop)"
	$(GO) run ./cmd/metis-desktop

dev-desktop: dev ## Alias for running Wails v3 standalone desktop app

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

lint: ## Run go vet and staticcheck (required when REQUIRE_STATICCHECK=1)
	@echo "==> Running linters"
	$(GO) vet ./...
	@if staticcheck -version >/dev/null 2>&1; then \
		staticcheck ./...; \
	elif [ "$${REQUIRE_STATICCHECK:-0}" = "1" ]; then \
		echo "ERROR: staticcheck is required (REQUIRE_STATICCHECK=1) but not installed" >&2; \
		exit 1; \
	fi

test: ## Run unit and integration tests
	@echo "==> Running tests"
	$(GO) test ./...

test-slow: ## Run full test suite with race detector
	@echo "==> Running race tests"
	mkdir -p reports
	$(GO) test -race -count=1 -timeout 20m ./...

test-pg: ## Run PostgreSQL and Valkey parity tests (requires METIS_TEST_PG_DSN / METIS_TEST_VALKEY_ADDR)
	@if [ -z "$${METIS_TEST_PG_DSN:-}" ] && [ -z "$${METIS_TEST_VALKEY_ADDR:-}" ]; then \
		echo "METIS_TEST_PG_DSN and METIS_TEST_VALKEY_ADDR are not set; skipping PostgreSQL/Valkey parity tests."; \
		echo "Set METIS_TEST_PG_DSN=postgres://... and METIS_TEST_VALKEY_ADDR=127.0.0.1:6379 to run live parity tests."; \
	else \
		echo "==> Running PostgreSQL and Valkey parity tests"; \
		$(GO) test -race -count=1 -timeout 20m ./internal/store ./internal/server ./cmd/metis ./internal/realtime; \
	fi

cover-check: ## Run tests and enforce per-package coverage thresholds
	@bash scripts/check-coverage.sh

fuzz: ## Run all 5 Go fuzz targets (FUZZTIME=60s in nightly CI)
	@echo "==> Running fuzz targets (FUZZTIME=$(FUZZTIME))"
	$(GO) test ./internal/acl -run=^$$ -fuzz=^FuzzACL$$ -fuzztime=$(FUZZTIME)
	$(GO) test ./internal/block -run=^$$ -fuzz=^FuzzOrderKey$$ -fuzztime=$(FUZZTIME)
	$(GO) test ./internal/block -run=^$$ -fuzz=^FuzzSpans$$ -fuzztime=$(FUZZTIME)
	$(GO) test ./internal/block -run=^$$ -fuzz=^FuzzURL$$ -fuzztime=$(FUZZTIME)
	$(GO) test ./internal/dbview -run=^$$ -fuzz=^FuzzFormula$$ -fuzztime=$(FUZZTIME)

bench: ## Run benchmarks
	@echo "==> Running benchmarks"
	@mkdir -p reports
	@set -o pipefail; $(GO) test -run=^$$ -bench=. -benchmem ./... | tee reports/bench.txt

bench-scale: ## Run ADR-034 multi-thousand-user scale verification benchmarks
	@echo "==> Running ADR-034 scale verification benchmarks"
	@mkdir -p reports
	@set -o pipefail; $(GO) test -run=^$$ -bench='Benchmark(HubPresence1000Clients|WatchNotifyDebounce10k|WindowedSidebarRender500Pages|VisitTrackerCoalesce10k|HTTPWorkspaceSearch100kACL)' -benchtime=25x -benchmem ./internal/realtime ./internal/server | tee reports/bench-scale.txt

e2e: ## Run portable Playwright E2E smoke suite (12 journeys)
	@echo "==> Running Playwright E2E smoke suite"
	cd e2e && npx playwright test tests/smoke.spec.js --project=chromium

security: ## Run Go vulnerability and static security scanners
	@echo "==> Running security scanners"
	@command -v govulncheck >/dev/null 2>&1 || { echo "ERROR: govulncheck not installed" >&2; exit 1; }
	@command -v gosec >/dev/null 2>&1 || { echo "ERROR: gosec not installed" >&2; exit 1; }
	govulncheck ./...
	gosec -exclude-generated -quiet ./...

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

build-desktop: ## Build Wails v3 standalone desktop binary (and Metis.app on macOS)
	@echo "==> Building desktop binary (dist/metis-desktop)"
	mkdir -p dist
	$(GO) build -trimpath -ldflags="$(LDFLAGS)" -o dist/metis-desktop ./cmd/metis-desktop
	@if [ "$$($(GO) env GOOS)" = "darwin" ]; then \
		echo "==> Assembling macOS app bundle (dist/Metis.app)"; \
		rm -rf dist/Metis.app; \
		mkdir -p dist/Metis.app/Contents/MacOS dist/Metis.app/Contents/Resources; \
		cp dist/metis-desktop dist/Metis.app/Contents/MacOS/metis-desktop; \
		chmod 0755 dist/Metis.app/Contents/MacOS/metis-desktop; \
		cp build/darwin/icon.icns dist/Metis.app/Contents/Resources/icon.icns; \
		sed "s/__VERSION__/$(patsubst v%,%,$(VERSION))/g" build/darwin/Info.plist > dist/Metis.app/Contents/Info.plist; \
		touch dist/Metis.app; \
		xattr -cr dist/Metis.app; \
		codesign --force --deep --sign - dist/Metis.app; \
		codesign --verify --deep --strict dist/Metis.app; \
	fi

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

install-smoke: ## Verify clean-environment binary migration, startup, healthz/readyz, and doctor
	@echo "==> Running clean install smoke test"
	@bash scripts/install-smoke.sh

check: fmt-check assets-check lint cover-check repo-check ## Gate: format, assets, lint, coverage, repository check

repo-check: ## Verify repository baseline, workflows, and dependency licenses
	@bash scripts/check-repo.sh

release: ## Build release archives, packages, SBOM, and SHA256SUMS (signed when RELEASE_SIGNING_KEY is set)
	@echo "==> Building release artifacts"
	@VERSION="$(VERSION)" RELEASE_VERSION="$(VERSION)" bash scripts/release.sh

verify-release: ## Verify dist/SHA256SUMS against dist/SHA256SUMS.sig (ed25519; requires RELEASE_SIGNING_PUBKEY)
	@echo "==> Verifying release checksums signature"
	@if [ -z "$${RELEASE_SIGNING_PUBKEY:-}" ]; then \
		echo "ERROR: RELEASE_SIGNING_PUBKEY is required (will not derive from private key)" >&2; \
		exit 1; \
	fi
	$(GO) run ./scripts/sign_release.go -verify -version "$(VERSION)" dist/SHA256SUMS dist/SHA256SUMS.sig

BUMP ?= patch

publish: ## Prepare release tag (BUMP=patch|minor|major|none), push to Forgejo, and mirror to GitHub
	@command -v tea >/dev/null 2>&1 || { echo "ERROR: tea CLI is required for publish"; exit 1; }
	@if [ "$$(git rev-parse --abbrev-ref HEAD)" != "main" ]; then \
		echo "ERROR: make publish must be run from the 'main' branch"; \
		exit 1; \
	fi
	@echo "==> Preparing release (bump=$(BUMP)) and pushing to Forgejo"
	@bash scripts/prepare-release.sh "$(BUMP)"
	@git push origin main --follow-tags
	@echo "==> Dispatching publish-github workflow on Forgejo (ref=main, bump=$(BUMP))"
	@tea api -X POST -d '{"ref":"main","inputs":{"ref":"main","bump":"$(BUMP)"}}' /repos/crueber/metis/actions/workflows/publish-github.yml/dispatches >/dev/null
