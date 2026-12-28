# Matching Service

Go service for the ride matching context. A bounded HTTP client queries Location Service and selects the nearest available driver; when Location is unavailable, the request remains pending. With `REDIS_URL`, ride state and atomic driver offers are shared across instances with short TTLs. Without it, an in-memory adapter supports isolated development.

## Requirements

- Go 1.27.5 (pinned in `.tool-versions` and `go.mod`)
- `make`, golangci-lint 2.16.0, govulncheck 1.10.0, and Gitleaks 8.30.1
- Docker for container builds

Install the pinned quality tools:

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
go install github.com/zricethezav/gitleaks/v8@v8.30.1
```

## Run

```sh
make hooks
HTTP_ADDR=:8080 go run ./cmd/matching-service
```

`HTTP_ADDR` defaults to `:8080`; `LOCATION_SERVICE_URL` defaults to `http://location-service:8080`. The Location API call has a 1.5 second timeout. The example `REDIS_URL` targets the local Compose Redis service. `/ready` checks configured Redis connectivity.

## Endpoints

- `GET /health`: process health
- `GET /ready`: process readiness
- `GET /metrics`: Prometheus text format
Configure `JWT_JWKS` with the same trusted public P-256 keys as Gateway. No signing key belongs in Matching. All ride routes require a bearer token. Guests can request, read and cancel only their own rides. Drivers can read live offers and accepted assignments and accept only their own live offers. Missing or invalid credentials return 401, disallowed roles and conflicting user IDs return 403, and inaccessible records return 404.

- `POST /v1/rides/request`: JSON `{ "userId", "pickupLat", "pickupLng" }` creates a requested ride. A nearby driver receives a temporary offer. Only acceptance changes the status to matched. Send one JSON object with a nonblank user ID and both numeric coordinates. Zero is valid. Missing or null coordinates and trailing content return 400 before matching.
- `GET /v1/rides/{id}`: reads current ride state.
- `POST /v1/rides/{id}/accept`: requires a live offer and a driver lock owned by this requested ride. Expired offers for the assigned driver return 409. A different driver receives 404.
- `POST /v1/rides/{id}/cancel`: transitions requested to cancelled.

All responses include a generated `X-Request-ID`; request logs use structured JSON.

Matching ignores empty or whitespace-padded driver IDs and missing or invalid distances. Each driver is tried once at its nearest reported distance within 0–5 km inclusive.

Ride state expires after five minutes. An atomic Redis script creates the ride together with its 30-second driver lock and offer. A lost response never triggers an unlock. Cancellation releases only a reservation still owned by the ride; competing requests try the next candidate. Redis failures return `503` rather than assigning a driver without a lock. Keys use `ps:matching:` and hashed identifiers. This adapter targets the local standalone Redis instance; Redis Cluster would require colocated script keys.

## Quality gates

```sh
make fmt
make fmt-check
make lint
make typecheck
make test
make test-integration
make build
make scan
make check
```

The hooks run local quality checks. Do not bypass them with `--no-verify`.
`make test-integration` requires local Redis and verifies shared offers, transitions, and expiry across two clients.

## Container

```sh
docker build -t matching-service:local .
docker run --rm -p 8080:8080 -e HTTP_ADDR=:8080 matching-service:local
```

## Data and boundaries

The service owns matching requests and offers in Redis. Durable assignment/audit records remain future workflow work. It calls Location Service through its API and must not read another service's database.

## Pull request quality

The **Required quality** job runs on pull requests and merge queue updates. It starts a disposable Redis instance. Reproduce the checks with that dependency running:

```sh
make check test-integration
gitleaks git --redact --no-banner .
make scan-image
```

Use a full Git checkout for history scanning. Docker pulls Trivy 0.69.3 automatically. Trivy caches its vulnerability database in the local Docker volume `symphony-trivy-db` and has a 15-minute timeout. The image scan rejects high and critical vulnerabilities, including those without a fix. A failed tool installation, unavailable database, or failed scan blocks the job.

## Runtime safety checks

Install NilAway with `go install go.uber.org/nilaway/cmd/nilaway@v0.0.0-20261223161700-00f5cfdb2c05`. Run `make check test-integration` for Staticcheck, context propagation, error handling, nil analysis, race and goroutine leak detection. Integration tests require 80% statement and instrumented line coverage. Go coverage profiles report statement blocks and do not measure branch coverage.

Configure `LOCATION_LOOKUP_TOKEN` with the same dedicated 43–128 character random base64url credential as Location. Matching sends it only to the configured Location endpoint and refuses redirects.
