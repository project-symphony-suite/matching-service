# Matching Service

Go service for the ride matching context. Phase 3 provides validated ride request, read, match, and cancel transitions over in-memory state. A bounded HTTP client queries Location Service and selects the nearest available driver; when Location is unavailable, the request remains pending. Redis/PostgreSQL state persistence is Phase 4 work.

## Requirements

- Go 1.27.5 (pinned in `.tool-versions` and `go.mod`)
- `make`, golangci-lint 2.16.0, govulncheck 1.10.0, and Gitleaks 8.30.1
- Docker for container builds

Install the pinned quality tools:

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
go install github.com/gitleaks/gitleaks/v8@v8.30.1
```

## Run

```sh
make hooks
HTTP_ADDR=:8080 go run ./cmd/matching-service
```

`HTTP_ADDR` defaults to `:8080`; `LOCATION_SERVICE_URL` defaults to `http://location-service:8080`. The Location API call has a 1.5 second timeout. `/ready` remains process-only until Redis and PostgreSQL are introduced in Phase 4.

## Endpoints

- `GET /health`: process health
- `GET /ready`: process readiness
- `GET /metrics`: Prometheus text format
- `POST /v1/rides/request`: JSON `{ "userId", "pickupLat", "pickupLng" }` creates a ride and marks it matched when a nearby driver is found; otherwise it remains requested.
- `GET /v1/rides/{id}`: reads current ride state.
- `POST /v1/rides/{id}/accept`: transitions requested to matched.
- `POST /v1/rides/{id}/cancel`: transitions requested to cancelled.

All responses include a generated `X-Request-ID`; request logs use structured JSON. No matching domain endpoints are implemented yet.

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

## Container

```sh
docker build -t matching-service:local .
docker run --rm -p 8080:8080 -e HTTP_ADDR=:8080 matching-service:local
```

## Data and boundaries

The service will own matching requests, offers, assignment state, and audit records. Redis will hold hot matching state, with PostgreSQL for durable state/audit. It will call Location Service through its API; it must not read another service's database. No external provider integration is implemented in this scaffold.
