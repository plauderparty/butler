# SPDX-License-Identifier: GPL-3.0-or-later
#
# Every build and test command runs inside Docker, so the host only needs
# make, docker, git and tar.

SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

include versions.env
export

VERSION ?= $(shell cat VERSION)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
IMAGE ?= $(IMAGE_REGISTRY)/$(IMAGE_OWNER)/$(IMAGE_NAME)
TAG ?= $(VERSION)

DOCKER ?= docker
COMPOSE ?= $(DOCKER) compose

# Persistent, gitignored caches so repeated Docker runs stay fast.
CACHE_DIR := $(CURDIR)/.cache

DOCKER_GO := $(DOCKER) run --rm \
	-u $(shell id -u):$(shell id -g) \
	-e HOME=/tmp \
	-e CGO_ENABLED=0 \
	-e GOTOOLCHAIN=local \
	-e GOMODCACHE=/src/.cache/gomod \
	-e GOCACHE=/src/.cache/gobuild \
	-v $(CURDIR):/src \
	-w /src \
	$(GO_IMAGE)

.PHONY: help build build-bin test test-race vet fmt fmt-check lint vuln deps-check deps-update ui-css \
	env registration dev up down restart logs ps pull up-ai down-ai logs-ai backup restore version-bump release-check release-test \
	prune-releases clean

help: ## Show this help (default)
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} \
		/^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)
	@printf "\nContainer image: %s:%s\nGo: %s\n" "$(IMAGE)" "$(TAG)" "$(GO_VERSION)"

# ---------------------------------------------------------------------------
# Build and test
# ---------------------------------------------------------------------------

build: ## Build the container image
	$(DOCKER) build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t $(IMAGE):$(TAG) \
		-t $(IMAGE):latest \
		.

build-bin: ## Compile the binary into ./bin
	@mkdir -p bin .cache
	$(DOCKER_GO) env VERSION=$(VERSION) COMMIT=$(COMMIT) BUILD_DATE=$(BUILD_DATE) \
		sh scripts/build.sh bin/butler

test: ## Run all unit tests
	@mkdir -p .cache
	$(DOCKER_GO) go test -tags goolm -count=1 ./...

test-race: ## Run tests with the race detector (requires CGO)
	$(DOCKER) run --rm \
		-e HOME=/root -e CGO_ENABLED=1 -e GOTOOLCHAIN=local \
		-v $(CURDIR):/src -w /src $(GO_IMAGE) \
		sh -c 'apk add --no-cache gcc musl-dev >/dev/null && go test -race -tags goolm -count=1 ./...'

vet: ## Run go vet
	@mkdir -p .cache
	$(DOCKER_GO) go vet -tags goolm ./...

ui-css: ## Rebuild the minified public website CSS
	@bash scripts/build-ui-css.sh

fmt: ## Format Go sources
	@mkdir -p .cache
	$(DOCKER_GO) gofmt -w $$(find . -name '*.go' -not -path './.cache/*')

fmt-check: ## Fail if sources are not formatted
	@mkdir -p .cache
	@out=$$( $(DOCKER_GO) gofmt -l $$(find . -name '*.go' -not -path './.cache/*') ); \
	if [ -n "$$out" ]; then echo "unformatted files:"; echo "$$out"; exit 1; fi

lint: ## Run golangci-lint
	@mkdir -p .cache
	$(DOCKER_GO) sh scripts/lint.sh

vuln: ## Run govulncheck
	@mkdir -p .cache
	$(DOCKER_GO) go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) -tags goolm ./...

deps-check: ## Show available module updates (read-only)
	@mkdir -p .cache
	$(DOCKER_GO) go list -m -u all

deps-update: ## Update dependencies in compatibility order, then verify
	@echo "==> 1/6 toolchain consistency"
	@bash scripts/version-check.sh
	@echo "==> 2/6 update modules"
	@mkdir -p .cache
	$(DOCKER_GO) sh -c 'go get -u ./... && go mod tidy && go mod verify'
	@echo "==> 3/6 format, vet"
	$(MAKE) fmt vet
	@echo "==> 4/6 tests"
	$(MAKE) test
	@echo "==> 5/6 vulnerability scan"
	$(MAKE) vuln
	@echo "==> 6/6 container build"
	$(MAKE) build
	@echo "Dependencies updated. Review go.mod/go.sum, then commit."
	@echo "GitHub Actions versions are managed by Dependabot, not silently rewritten."

# ---------------------------------------------------------------------------
# Runtime
# ---------------------------------------------------------------------------

env: ## Create .env and writable data/appservice directories
	@test -f .env || { cp .env.example .env; chmod 600 .env; echo "created .env from .env.example - fill in the secrets"; }
	@mkdir -p data appservice
	@$(DOCKER) run --rm -v "$(CURDIR)/data:/data" -v "$(CURDIR)/appservice:/appservice" $(ALPINE_IMAGE) chown -R 10001:10001 /data /appservice

registration: env ## Generate or update the appservice registration YAML
	$(COMPOSE) run --rm --build butler appservice registration

dev: env ## Run the stack with live code reload and unified container logs
	@bash scripts/dev.sh

up: env ## Build and start the stack
	VERSION=$(VERSION) COMMIT=$(COMMIT) BUILD_DATE=$(BUILD_DATE) $(COMPOSE) up -d --build

down: ## Stop the stack
	$(COMPOSE) down

restart: ## Restart the bot container
	$(COMPOSE) restart butler

logs: ## Follow container logs
	$(COMPOSE) logs -f --tail=200 butler

ps: ## Show container status
	$(COMPOSE) ps

pull: ## Pull the released image
	$(COMPOSE) pull butler

up-ai: env ## Start the stack with the optional local assistant overlay
	VERSION=$(VERSION) COMMIT=$(COMMIT) BUILD_DATE=$(BUILD_DATE) $(COMPOSE) -f docker-compose.yml -f docker-compose.ai.yml up -d --build

down-ai: ## Stop the stack including the assistant overlay
	$(COMPOSE) -f docker-compose.yml -f docker-compose.ai.yml down

logs-ai: ## Follow bot and assistant logs from the overlay stack
	$(COMPOSE) -f docker-compose.yml -f docker-compose.ai.yml logs -f --tail=200 butler ai

backup: ## Stop the bot and archive ./data (offline, consistent)
	@mkdir -p backups
	$(COMPOSE) stop butler || true
	@$(DOCKER) run --rm \
		-v "$(CURDIR)/data:/data:ro" \
		-v "$(CURDIR)/backups:/backups" \
		$(ALPINE_IMAGE) \
		tar -czf /backups/butler-$$(date -u +%Y%m%dT%H%M%SZ).tar.gz -C / data
	$(COMPOSE) start butler || true
	@ls -1t backups | head -1

restore: ## Restore ./data from FILE=backups/butler-....tar.gz
	@test -n "$(FILE)" || { echo "usage: make restore FILE=backups/butler-....tar.gz"; exit 1; }
	@test -f "$(FILE)" || { echo "missing $(FILE)"; exit 1; }
	$(COMPOSE) stop butler || true
	@rm -rf data && mkdir -p data
	@$(DOCKER) run --rm \
		-v "$(CURDIR)/data:/data" \
		-v "$(CURDIR)/$(dir $(FILE)):/backup:ro" \
		$(ALPINE_IMAGE) \
		sh -c 'tar -xzf "/backup/$(notdir $(FILE))" -C / && chown -R 10001:10001 /data'
	@echo "restored $(FILE)"

# ---------------------------------------------------------------------------
# Release
# ---------------------------------------------------------------------------

version-bump: ## Bump VERSION to YYYY.MM.N for the current UTC month
	@bash scripts/release.sh bump
	@cat VERSION

release-check: ## Validate VERSION and local release preconditions
	@bash scripts/release.sh check

release-test: ## Test release version and retention rules
	@bash scripts/release-test.sh

prune-releases: ## Show which old releases/tags/images/runs would be removed
	@bash scripts/release.sh prune --keep 4 "$(VERSION)"

clean: ## Remove build artifacts (never touches ./data)
	rm -rf bin .cache
