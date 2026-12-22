SHELL := /bin/sh
.PHONY: fmt fmt-check lint typecheck test test-integration build scan check hooks

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*')

fmt-check:
	@test -z "$$(gofmt -l $$(find . -name '*.go' -not -path './vendor/*'))" || { gofmt -l $$(find . -name '*.go' -not -path './vendor/*'); exit 1; }

lint:
	golangci-lint run --timeout=5m

typecheck:
	go vet ./...
	go test -run '^$$' ./...

test:
	go test -race -cover ./...

test-integration:
	REDIS_URL="$${REDIS_URL:-redis://127.0.0.1:6379}" go test -tags=integration -race ./...

build:
	mkdir -p bin
	go build -o bin/matching-service ./cmd/matching-service

scan:
	govulncheck ./...
	gitleaks dir . --no-banner

check: fmt-check lint typecheck test build scan

hooks:
	git config core.hooksPath .githooks
