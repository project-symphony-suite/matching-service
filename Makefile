SHELL := /bin/sh
.PHONY: fmt fmt-check lint typecheck test test-integration build scan check hooks

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*')

fmt-check:
	@test -z "$$(gofmt -l $$(find . -name '*.go' -not -path './vendor/*'))" || { gofmt -l $$(find . -name '*.go' -not -path './vendor/*'); exit 1; }

lint:
	golangci-lint run --timeout=5m --build-tags=integration
	nilaway -tags=integration ./...

typecheck:
	go vet ./...
	go test -run '^$$' ./...

test:
	go test -race -cover ./...

test-integration:
	mkdir -p bin
	REDIS_URL="$${REDIS_URL:-redis://127.0.0.1:6379}" go test -tags=integration -race -count=1 -timeout=2m -coverprofile=bin/coverage.out ./...
	awk -f scripts/coverage.awk bin/coverage.out

build:
	mkdir -p bin
	go build -o bin/matching-service ./cmd/matching-service

scan:
	govulncheck ./...
	gitleaks dir . --no-banner

check: fmt-check lint typecheck test build scan

hooks:
	git config core.hooksPath .githooks

.PHONY: scan-image
scan-image:
	docker build --tag matching-service:quality .
	@set -eu; archive=$$(mktemp); trap 'rm -f "$$archive"' EXIT; \
	  docker save matching-service:quality > "$$archive"; \
	  docker run --rm -v symphony-trivy-db:/root/.cache/trivy -v "$$archive:/image.tar:ro" aquasec/trivy:0.69.3 image --timeout 15m --input /image.tar --scanners vuln --severity HIGH,CRITICAL --exit-code 1
