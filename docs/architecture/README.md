# Architecture

`eshu-collector-grafana` runs one bounded Grafana collection per claim. It ships both as Go packages (`collector`, `grafana`, `grant`) and as a standalone `cmd/collector` binary and container image (`Dockerfile`, `manifest.yaml`, `config.example.yaml`, `request.example.json`). Scheduling, admission, storage, and retries remain with the Eshu core host.

## How a claim flows

```mermaid
flowchart LR
    H["Eshu core host"] -->|"claim + config (stdin or Go call)"| S["ClaimedSource.Collect"]
    S --> C["HTTPClient"]
    C -->|"eight GET reads"| G["Grafana API"]
    C --> N["Bounded CollectionResult"]
    N --> E["Envelope constructors"]
    E -->|"collector.Result"| H
```

In plain steps: the host hands over a claim (either over stdin as a `collector-sdk/v1alpha1` JSON request to `cmd/collector` or via Go calls into `grafana.ClaimedSource`), the collector validates the claim and matches its scope to a configured target, fetches bounded metadata across eight read-only GET endpoints, wraps the snapshot into facts, and returns one `collector.Result`. If Grafana fails, the collector returns a classified failure and leaves retry policy to the host.

## Grant enforcement

```mermaid
sequenceDiagram
    participant Host
    participant Collect as ClaimedSource.Collect
    participant Grant as grant.Check
    participant Grafana as Grafana API
    Host->>Collect: Collect(ctx, claim, grant)
    Collect->>Grant: Check(grant, now) if delivered
    alt grant delivered but invalid
        Grant-->>Collect: ErrDenied (wrapped)
        Collect-->>Host: terminal failure, no provider contact
    else grant absent or valid
        Collect->>Collect: match claim to configured target
        Collect->>Grafana: eight bounded GET reads
        Grafana-->>Collect: metadata
        Collect-->>Host: Result with facts
    end
```

Host requests carry no grant field because host-side admission already authorized the claim. When a grant is absent (the exactly zero grant), `Collect` proceeds under that admission; when any non-zero grant is delivered, `grant.Check` validates it before any HTTP call reaches Grafana and fails closed with `ErrDenied` on any mismatch. This is an explicit trust boundary, not a placeholder: grant issuance, revocation, and the registry admission decision are core host responsibilities, and the core contract defines no grant signature scheme (no authority key, no signing envelope) for a collector to verify. The collector therefore invents no local signing protocol; its edge check is the fail-closed second gate that rejects any delivered grant deviating from the exact producer, version, scope, kind set, schema versions, and expiry core issues.

## Auth and permissions

```mermaid
flowchart LR
    Env["token_env (GRAFANA_TOKEN)"] -->|"Bearer glsa_ token"| Client["HTTPClient"]
    Client -->|"GET only"| API["Grafana API"]
    API -->|"Viewer / *:read RBAC"| Scope["8 read-only endpoints"]
    API -->|"401"| Term["terminal auth_denied"]
    API -->|"403"| Part["partial permission_hidden"]
```

Only `Authorization: Bearer <token>` is accepted; Basic auth, inline URL credentials, and empty tokens fail before any HTTP request leaves the process.

## Key vocabulary

- **Claim** — one bounded unit of work from the host, carrying collector instance, scope, and generation identity.
- **Grant** — a core-issued permission record covering producer identity, version, scope, exact fact kinds, schema versions, and expiry.
- **Observed vs declared** — this collector reports only what Grafana serves live (observed). Declared state belongs to core and GitOps collectors. `declared_uids` and `observed_only_hint` only attach comparison hints.
- **Fingerprint** — a SHA-256 hash emitted alongside sanitized metadata so downstream consumers can correlate values without storing raw secrets or unsanitized URLs.

## What comes out

The `grafana` package emits six fact kinds, each at schema version `1.0.0` with source confidence `reported`:

| Kind | Emitted per | Endpoints |
| --- | --- | --- |
| `observability.source_instance` | configured Grafana target | target summary and stats |
| `observability.observed_dashboard` | folder, dashboard, or datasource | `GET /api/search`, `GET /api/datasources`, `GET /api/dashboards/uid/{uid}`, `GET /api/folders/{uid}` |
| `observability.observed_rule` | live alert rule | `GET /api/v1/provisioning/alert-rules` |
| `observability.contact_point` | notification contact point and routing policy | `GET /api/v1/provisioning/contact-points`, `GET /api/v1/provisioning/policies` |
| `observability.active_alert` | firing, pending, or suppressed alert | `GET /api/alertmanager/grafana/api/v2/alerts` |
| `observability.coverage_warning` | permission gap, rate limit, staleness, unsupported endpoint, or truncation | any read above |

When a read is partial or hits a client-side limit (`resource_limit` or `max_search_pages`), the returned `collector.Result` sets `state: partial` and includes a warning status so clipped snapshots are never treated as complete.

## Host scope cursor

When the host injects `config.host_scope_cursor`, `Handler.HandleWithCursor` (`cursor.go`) compares the content digest (`generation.freshness_hint`) of a clean collection against the stored cursor. Complete, non-partial scans carrying only informational domain warnings (`stale` from `stale_after`, `manual_provider_resource` from `observed_only_hint`) are covered by the content digest and still advance or short-circuit to `unchanged` (zero facts) when the digest, config fingerprint, digest version, and 24-hour age cap all match.

On any committed `partial` result or degraded `complete` result (API/coverage-loss warnings such as `permission_hidden`, `rate_limited`, `unsupported`, `partial`, or `truncated`, any unrecognized or unrepresented warning, a `partial` or `failure` status, or an unusable digest), the collector advances the cursor to the unconfirmed sentinel `{"cursor_value": "grafana-unconfirmed"}` (`hold: false`, no metadata) rather than holding the prior digest. Overwriting the stored cursor ensures a later clean recovery cannot match the older digest and return `unchanged` while the graph holds degraded evidence; a stored `grafana-unconfirmed` cursor always misses (`miss`/`other`, as `eshu-sdk/collector/scopecursor v0.6.1` normalizes logical reason `unconfirmed` to `"other"`) on the next clean claim and never matches `unchanged`. Retryable and terminal results never emit a `"cursor"` object (stderr emits a `scope_cursor` diagnostic only if the injected `host_scope_cursor` was malformed, logged as `ignored_invalid`).

Facts carry plaintext structural metadata (titles, names, folder references, tags, sanitized URLs, panel datasource/metric/query/label references, non-secret contact point targets, and active alert metadata) alongside legacy SHA-256 fingerprints. Datasource credentials (`basicAuthPassword`, `secureJsonData`), webhook secrets, `routing_key`, `integration_key`, bearer tokens, passwords, auth headers, and private contact emails or phones are always redacted.

## Package layout

- **Root package (`collector`)** (`request.go`, `config.go`, `handler.go`, `cursor.go`, `contract.go`, `manifest_embed.go`): decodes `collector-sdk/v1alpha1` stdin requests, validates activation config, resolves `token_env` and `ESHU_GRAFANA_COLLECTOR_INSTANCE_ID` from the environment, evaluates the host scope cursor (`grafana-cursor-v1` digest and `grafana-unconfirmed` sentinel), and embeds `manifest.yaml`.
- **`cmd/collector`**: stdin/stdout CLI entrypoint (`--sdk-stdio` default) plus the `seed` subcommand used by the extension host init container to stage the binary and embedded manifest.
- **`grafana`**: claim-driven collection (`NewClaimedSource`, `ClaimedSource.Collect`), bounded REST client (`NewHTTPClient`), envelope constructors (`New*Envelope`), redaction, and locked schema version enforcement (`SchemaVersionForKind`, `CheckSchemaVersion`).
- **`grant`**: emission-edge grant validation (`Check`, `CoveredKinds`, `ErrDenied`) verifying producer `dev.eshu.collector.grafana`, version `0.2.1`, scope `grafana`, the exact six observed kinds at schema `1.0.0`, and expiry (plus 720-hour max lifetime when `IssuedAt` is populated). Issuance and admission stay core-owned per the trust boundary above: core defines no grant signature scheme, so this package enforces the delivered grant's shape fail-closed instead of inventing a collector-local one.

## Boundaries

This collector never persists state (no database, graph, queue, or lease handle), never writes to Grafana, never emits declared fact kinds, never decides admission or retry timing, and never places tokens, credential-bearing URLs, datasource credentials, webhook or routing secrets, private emails/phones, or raw provider response bodies into facts, logs, or statuses.
