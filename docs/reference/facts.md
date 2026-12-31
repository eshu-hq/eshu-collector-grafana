# Facts reference

## What comes out

The `grafana` package emits six kinds of fact. Each one carries schema version `1.0.0` and source confidence `reported`, which just means Grafana itself told us the value.

| Kind | You'll see one per… | Which read feeds it |
| --- | --- | --- |
| `observability.source_instance` | configured Grafana target | the target you configured |
| `observability.observed_dashboard` | folder, dashboard, or datasource seen live | `GET /api/search`, `GET /api/datasources`, `GET /api/dashboards/uid/{uid}`, `GET /api/folders/{uid}` |
| `observability.observed_rule` | live alert rule | `GET /api/v1/provisioning/alert-rules` |
| `observability.contact_point` | notification contact point and routing policy | `GET /api/v1/provisioning/contact-points`, `GET /api/v1/provisioning/policies` |
| `observability.active_alert` | firing, pending, or suppressed alert | `GET /api/alertmanager/grafana/api/v2/alerts` |
| `observability.coverage_warning` | gap we want you to know about | any read above that hit a limit or a snag |

A warning covers the honest imperfections: data your token can't see, throttling, stale evidence, a partial read, or a resource class that hit its cap. When a read comes back partial or truncated, the result says so with a partial state and a warning status. You'll never mistake a clipped snapshot for a complete one.

Facts carry plaintext structural metadata (titles, names, folder references, tags, sanitized URLs, panel datasource/metric/query/label references, non-secret routing targets, and active alert metadata) alongside legacy SHA-256 fingerprints for backward compatibility. Datasource credentials (`basicAuthPassword`, `secureJsonData`), webhook secrets, `routing_key`, `integration_key`, bearer tokens, passwords, auth headers, and private contact emails or phones stay out. Always.

## The Grafana reads

| Endpoint | Feeds |
| --- | --- |
| `GET /api/search` | folders and dashboards |
| `GET /api/datasources` | datasources |
| `GET /api/dashboards/uid/{uid}` | dashboard panel counts, datasource refs, tags, referenced metrics/queries/labels, and `updated_at` |
| `GET /api/folders/{uid}` | folder `updated_at` metadata when omitted from search |
| `GET /api/v1/provisioning/alert-rules` | alert rules, evaluation metadata, and referenced datasources |
| `GET /api/v1/provisioning/contact-points` | notification contact points (non-secret metadata only) |
| `GET /api/v1/provisioning/policies` | notification routing policies and matchers |
| `GET /api/alertmanager/grafana/api/v2/alerts` | active alerts and rule active alert counts |

## Which SDK versions you're pinned to

Exact pins from `go.mod`, with no `replace` directives. If these ever drift from the file, trust the file and fix this page.

| Module | Pin |
| --- | --- |
| `github.com/eshu-hq/eshu-sdk/collector` | `v0.6.1-0.20261231031356-9fb3a9305f32` |
| `github.com/eshu-hq/eshu-sdk/factschema` | `v0.4.0` |
| `github.com/eshu-hq/eshu-sdk/otel` | `v0.1.0` |
| `github.com/eshu-hq/eshu-sdk/runtimecontract` | `v0.5.0` |

The module itself is `github.com/eshu-hq/eshu-collector-grafana` and `go.mod` asks for Go `1.26.12`. One known gap to keep in mind: the pinned `factschema` has no per-kind schema-version helper yet, so the locked `1.0.0` map lives in `grafana/schema.go` until the SDK grows one. Don't widen that map on your own.
