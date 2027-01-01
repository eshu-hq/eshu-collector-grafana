# Usage guide

`eshu-collector-grafana` can run as a stdin/stdout collector (`cmd/collector` or container image) or be embedded directly as a Go library. Start with the [quickstart in the root README](../../README.md#quickstart) for a minimal first run; this guide covers Grafana authentication, binary execution, Go wiring, and local verification.

Field tables live in [Configuration](../reference/configuration.md), and endpoint and SDK version details live in [Facts](../reference/facts.md). Live metrics, spans, and logs are documented in [Telemetry](../reference/telemetry.md), with runbook notes in the [operations guide](operations.md).

## Grafana authentication

`HTTPClient` authenticates with **Bearer token authentication only**, sending `Authorization: Bearer <token>` on every request. Basic auth, credentials embedded in `base_url` (such as `https://user:pass@...`), and unauthenticated requests are rejected before any HTTP call is made.

### Recommended credential setup

1. In Grafana, open **Administration -> Users and access -> Service accounts** and create a dedicated read-only service account (for example `eshu-collector`).
2. Assign the minimum built-in role **`Viewer`**.
3. If your Grafana instance enforces fine-grained RBAC that restricts datasources or alerting provisioning beyond `Viewer`, grant read-only RBAC actions (`dashboards:read`, `folders:read`, `datasources:read`, `alert.rules:read`, `alert.notifications:read`, and `alert.instances:read`) covering the eight GET endpoints below.
4. Generate a Service Account token (`glsa_...`) and store it in your secret store or environment.

### Endpoints and HTTP status behavior

The collector sends read-only `GET` requests to eight endpoints:

- `GET /api/search`
- `GET /api/datasources`
- `GET /api/dashboards/uid/{uid}`
- `GET /api/folders/{uid}`
- `GET /api/v1/provisioning/alert-rules`
- `GET /api/v1/provisioning/contact-points`
- `GET /api/v1/provisioning/policies` (only called when contact points are present)
- `GET /api/alertmanager/grafana/api/v2/alerts`

Status handling:

- **HTTP `401` (Unauthorized):** fails the claim terminally as `auth_denied` with zero facts.
- **HTTP `403` (Forbidden):** records an `observability.coverage_warning` with reason `permission_hidden`, marks the result `partial`, and continues reading the remaining endpoints.
- **HTTP `404` / `405`:** records an `unsupported` coverage warning and continues.
- **HTTP `429`:** retries up to twice, then records a `rate_limited` coverage warning if still throttled.

The token never appears in facts, logs, or status messages.

## Running `cmd/collector`

`cmd/collector` reads one `collector-sdk/v1alpha1` JSON request from stdin and writes one `collector.Result` JSON object to stdout.

1. Start from [`request.example.json`](../../request.example.json) and replace `config.targets[0].base_url` with your Grafana URL.
2. Export the environment variable named by `token_env` (defaults to `GRAFANA_TOKEN` in the example files):

```bash
export GRAFANA_TOKEN="glsa_your_service_account_token"
export ESHU_GRAFANA_COLLECTOR_INSTANCE_ID="collector-grafana"

go run ./cmd/collector --sdk-stdio < request.example.json
```

`ESHU_GRAFANA_COLLECTOR_INSTANCE_ID` is optional: when set, it pins the process to one collector instance ID (claims for another instance fail terminally); when unset, `Handler` falls back to `claim.instance_id`.

For host-managed deployments, copy [`config.example.yaml`](../../config.example.yaml) and keep `scope_id`, `instance_id`, and `sourceSystem` stable so fact keys remain consistent across runs.

## Embedding the Go library

```bash
go get github.com/eshu-hq/eshu-collector-grafana
```

```go
import (
    "github.com/eshu-hq/eshu-collector-grafana/grafana"
    "github.com/eshu-hq/eshu-collector-grafana/grant"
)
```

Build the source once with `grafana.NewClaimedSource(grafana.SourceConfig{...})`, then call `Collect(ctx, claim, grant)` once per claim:

```go
source, err := grafana.NewClaimedSource(grafana.SourceConfig{
    CollectorInstanceID: "collector-grafana",
    Targets: []grafana.TargetConfig{{
        ScopeID:    "grafana:prod",
        InstanceID: "grafana-prod",
        BaseURL:    "https://grafana.example.com",
        Token:      resolvedBearerToken,
        Enabled:    true,
    }},
})
```

Unlike `cmd/collector`, the `grafana` package reads no environment variables on its own. Your host resolves the Grafana Service Account token from its secret store or environment and passes the string in `TargetConfig.Token`. Treat `TargetConfig` as secret-bearing in memory and do not log or dump it wholesale.

A successful `Collect` returns a `collector.Result`. A provider failure returns a classified `transport.ProviderFailure`, leaving retry policy to the host.

### Testing seams

- Supply `SourceConfig.ClientFactory` to return a fake `grafana.EvidenceClient` in unit tests without hitting HTTP.
- Supply `SourceConfig.Now` for deterministic timestamps and staleness checks.
- Supply `SourceConfig.Metrics` to wire counters and durations into your telemetry, or pass `grafana.DiscardMetrics()`.

## Local checks before pushing

```bash
make ci     # lint + test + race, the full local check
make lint   # vet, golangci-lint, format diff, actionlint, tidy diff, 500-line cap
make test   # go build ./... and go test ./... -count=1
make race   # race tests plus the coverage floor (91.5%)
```

CI in `.github/workflows/ci.yml` is authoritative, and `make ci` is the local floor before push. The `image` lane builds `Dockerfile` and is checked by `ci_image_lane_test.go`. `.github/workflows/release.yml` publishes the image on pushes to `main` and on version tags; a version tag must match `metadata.version` in `manifest.yaml` and point at the protected `main` head. When editing fetch or envelope logic, keep `grafana/extraction_prep_mirror_test.go`, `grafana/extraction_prep_golden_test.go`, and `TestCollectEmitsValidatorCleanResult` green without weakening assertions.
