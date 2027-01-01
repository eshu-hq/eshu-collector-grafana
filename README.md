# eshu-collector-grafana

`eshu-collector-grafana` reads live Grafana metadata and returns checked fact records that Eshu stores as observability evidence. Within Eshu's context graph, these facts link live dashboards, alert rules, active alerts, and datasources to the services and infrastructure they monitor across your delivery supply chain. It ships both as a Go library and as a runnable `cmd/collector` binary and container image: one bounded work request (a claim) goes in on stdin and one `collector-sdk/v1alpha1` result comes out on stdout. Neither keeps a schedule or writes to Grafana.

```mermaid
flowchart LR
    H["Eshu core host"] -->|"one claim"| L["eshu-collector-grafana"]
    L -->|"eight GET reads"| G["Grafana API"]
    L -->|"one result with facts"| H
```

## Should you reach for this?

Use this collector when Eshu needs live observations of Grafana dashboards, folders, datasources, alert rules, contact points, and active alerts (six fact kinds, collector version `0.2.1`, read from eight read-only GET endpoints).

Skip it if you want a standalone exporter, a dashboard backup tool, or anything that mutates Grafana. The binary runs one claim per invocation from stdin and never modifies Grafana.

Facts carry plaintext structural metadata (titles, names, folder references, tags, sanitized URLs, panel datasource/metric/query/label references, non-secret contact point routing metadata, and active alert metadata) alongside legacy SHA-256 fingerprints while strictly redacting credentials, secrets, webhook URLs, routing/integration keys, bearer tokens, passwords, auth headers, and private contact emails or phones. See [the facts reference](docs/reference/facts.md) for the exact endpoint and kind contract.

Host requests carry no grant field — host-side admission already allowed the claim — so collection proceeds when no grant is delivered and fails closed only when a delivered grant is invalid. See [`grant.example.json`](grant.example.json) for the grant shape enforced when one is present.

## Quickstart

### Run one claim with `cmd/collector`

Copy or edit [`request.example.json`](request.example.json) so `config.targets[0].base_url` points to your Grafana URL, export a Grafana Service Account token in the environment variable named by `token_env` (`GRAFANA_TOKEN`), and pipe the request into `cmd/collector`:

```bash
export GRAFANA_TOKEN="glsa_your_service_account_token"
export ESHU_GRAFANA_COLLECTOR_INSTANCE_ID="collector-grafana"

go run ./cmd/collector --sdk-stdio < request.example.json
```

`cmd/collector` also accepts no flags (defaulting to `--sdk-stdio`). To run the published container image with the same request file:

```bash
docker run --rm -i \
  -e GRAFANA_TOKEN \
  -e ESHU_GRAFANA_COLLECTOR_INSTANCE_ID=collector-grafana \
  ghcr.io/eshu-hq/eshu-collector-grafana < request.example.json
```

For host-managed activation, see [`config.example.yaml`](config.example.yaml) and [`manifest.yaml`](manifest.yaml).

### Use the Go library

```bash
go get github.com/eshu-hq/eshu-collector-grafana
```

```go
import (
    "github.com/eshu-hq/eshu-collector-grafana/grafana"
    "github.com/eshu-hq/eshu-collector-grafana/grant"
)
```

Build a source with `grafana.NewClaimedSource`, then call `Collect(ctx, claim, grant)` for each claim. If a delivered grant is invalid, the call fails before any HTTP request reaches Grafana; an absent grant proceeds under host-side admission.

## Required permissions and least-privilege token scopes

`eshu-collector-grafana` authenticates to Grafana with **Bearer token authentication only** (`Authorization: Bearer <token>`). Basic auth, inline credentials in `base_url`, non-loopback `http://` URLs (`https://` is required for non-loopback hosts), and unauthenticated requests are rejected before any HTTP call; an empty token fails source construction.

Create a dedicated **Grafana Service Account** and generate a Service Account token (`glsa_...`) with read-only access:

- **Minimum built-in role:** `Viewer` (read-only). No `Editor`, `Admin`, or write scopes are needed — the collector issues only `GET` requests with no request body and never mutates Grafana.
- **Fine-grained RBAC scopes (when restricted beyond `Viewer`):** If your Grafana deployment restricts `/api/datasources` or `/api/v1/provisioning/*` beyond the built-in `Viewer` role, grant read-only RBAC actions: `dashboards:read`, `folders:read`, `datasources:read`, `alert.rules:read`, `alert.notifications:read`, and `alert.instances:read`.
- **Read-only GET endpoints accessed:**
  - `GET /api/search` (folders and dashboards)
  - `GET /api/datasources` (datasources)
  - `GET /api/dashboards/uid/{uid}` (dashboard detail and panel queries)
  - `GET /api/folders/{uid}` (folder metadata when omitted from search)
  - `GET /api/v1/provisioning/alert-rules` (alert rules)
  - `GET /api/v1/provisioning/contact-points` (notification contact points)
  - `GET /api/v1/provisioning/policies` (notification routing policies; called only when contact points exist)
  - `GET /api/alertmanager/grafana/api/v2/alerts` (active alerts)
- **Partial-permission and auth-failure behavior:** An HTTP `403` on an individual endpoint emits an `observability.coverage_warning` (`permission_hidden`) and returns a `partial` result so readable endpoints still emit facts. An HTTP `401` fails the claim terminally as `auth_denied` with zero facts.
- **Environment variables (`cmd/collector`):**
  - The variable named by `config.targets[].token_env` (for example `GRAFANA_TOKEN`): supplies the Bearer token. Secrets travel only by env var name, never inline in config.
  - `ESHU_GRAFANA_COLLECTOR_INSTANCE_ID` (optional): binds the process to one collector instance ID (claims for another instance fail terminally). When unset, `Handler` falls back to `claim.instance_id`.

Full field tables live in [the configuration reference](docs/reference/configuration.md) and wiring details in [the usage guide](docs/guides/usage.md).

## Documentation

| Topic | Document |
| --- | --- |
| Central Eshu documentation | [docs.geteshu.com](https://docs.geteshu.com/) · [eshu-hq/eshu docs](https://github.com/eshu-hq/eshu/blob/main/docs/public/index.md) |
| Architecture, data flow, and boundaries | [docs/architecture/README.md](docs/architecture/README.md) |
| Host wiring, auth setup, and test seams | [docs/guides/usage.md](docs/guides/usage.md) |
| Activation config, env vars, and Go API fields | [docs/reference/configuration.md](docs/reference/configuration.md) |
| Emitted fact kinds, endpoints, and SDK pins | [docs/reference/facts.md](docs/reference/facts.md) |
| Live OTEL metrics, spans, logs, and propagation | [docs/reference/telemetry.md](docs/reference/telemetry.md) |
| Operations and triage | [docs/guides/operations.md](docs/guides/operations.md) |
| Full docs index | [docs/README.md](docs/README.md) |

Package comments in [`doc.go`](doc.go), [`grafana/doc.go`](grafana/doc.go), and [`grant/doc.go`](grant/doc.go) document each package's contract.

## Related repositories

- [Eshu documentation](https://docs.geteshu.com/): central guides, architecture, and reference for the full Eshu platform.
- [eshu](https://github.com/eshu-hq/eshu): core platform and extension host owning admission, storage, and claims.
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): collector protocol and fact-schema modules pinned in [the facts reference](docs/reference/facts.md).
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy): deployment manifests for Eshu components. Releases publish the container image to GHCR.
- [Collector and Reducer Readiness](https://github.com/eshu-hq/eshu/blob/main/docs/public/reference/collector-reducer-readiness.md), [Start Here](https://github.com/eshu-hq/eshu/blob/main/docs/public/start-here.md), and the [Repository Map](https://github.com/eshu-hq/eshu/blob/main/REPOSITORIES.md).

## Development

Run `make ci` before pushing. That runs lint, unit tests (including the offline producer-fixture conformance check `go test -v -count=1 -run TestProducerFixtureConformance ./...`), and the race lane with its coverage floor. Details are in [CONTRIBUTING.md](CONTRIBUTING.md).

## Contributing, security, and license

Contributions go through [CONTRIBUTING.md](CONTRIBUTING.md). Keep Go files under 500 lines and do not lower the coverage floor.

The license is MIT; see [LICENSE](LICENSE). Source files carry an SPDX MIT header. Report security problems privately through [GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new); see the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md). Do not open a public issue for a vulnerability.
