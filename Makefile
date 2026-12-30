# make build | test | image | deploy DEPLOY_HOST=user@host
SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.NOTPARALLEL:
.PHONY: build test image deploy preflight

# The time of the build (UTC), then the commit if there is one.
ifndef VERSION
COMMIT  := $(shell git rev-parse --short --verify -q HEAD 2>/dev/null)
VERSION := $(shell date -u +%Y%m%d-%H%M%S)$(if $(COMMIT),-$(COMMIT))
endif

DEPLOY_HOST ?=
# Relative to the home folder on DEPLOY_HOST.
DEPLOY_DIR ?= services/ntfy-mcp

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/ntfy-mcp ./cmd/ntfy-mcp

test:
	go vet ./...
	go test -race ./...

image:
	docker build --platform linux/amd64 --build-arg VERSION=$(VERSION) -t ntfy-mcp:$(VERSION) -t ntfy-mcp:latest .

# config.toml and .env are only ever checked for on the server, never sent or shown.
preflight:
	@test -n "$(DEPLOY_HOST)" || { echo "Set DEPLOY_HOST, e.g. make deploy DEPLOY_HOST=user@host" >&2; exit 1; }
	@ssh "$(DEPLOY_HOST)" 'cd "$(DEPLOY_DIR)" || { echo "Create $(DEPLOY_DIR) on the server first, with config.toml and .env in it" >&2; exit 1; }; \
		for f in config.toml .env; do test -f $$f || { echo "$$f is missing from $(DEPLOY_DIR) on the server: see README.md" >&2; exit 1; }; done; \
		test -n "$$(find config.toml -perm -004)" || { echo "The container can not read config.toml: run chmod 644 config.toml" >&2; exit 1; }; \
		if grep -q "^NTFY_MCP_VERSION=" .env; then echo "The server .env pins NTFY_MCP_VERSION: remove that line to deploy" >&2; exit 1; fi'

deploy: preflight test image
	docker save ntfy-mcp:$(VERSION) ntfy-mcp:latest | gzip | ssh "$(DEPLOY_HOST)" 'bash -o pipefail -c "gunzip | docker load"'
	ssh "$(DEPLOY_HOST)" 'cat > "$(DEPLOY_DIR)/docker-compose.yml.new"' < docker-compose.yml
	ssh "$(DEPLOY_HOST)" 'cd "$(DEPLOY_DIR)" && docker compose -f docker-compose.yml.new config -q && mv docker-compose.yml.new docker-compose.yml && \
		{ docker compose up -d --wait --wait-timeout 90 || { docker compose logs --tail 20; exit 1; }; }'
	@echo "Deployed ntfy-mcp:$(VERSION), and it is healthy"
