# Configuration reference

`eshu-collector-grafana` accepts configuration in two forms:

1. **Activation config (JSON/YAML)** passed to `cmd/collector` inside the `config` field of a stdin request (see [`request.example.json`](../../request.example.json) and [`config.example.yaml`](../../config.example.yaml)) and parsed by `collector.ParseSettings`.
2. **Go structs** (`grafana.SourceConfig` and `grafana.TargetConfig`) passed directly to `grafana.NewClaimedSource`.

For authentication walkthroughs and wiring examples, see [the usage guide](../guides/usage.md).

## Authentication and environment variables

`grafana.HTTPClient` supports **Bearer token authentication only** (`Authorization: Bearer <token>`). Basic auth, inline URL credentials (`https://user:pass@...`), and unauthenticated requests are rejected before any provider call. Use a **Grafana Service Account token** with at least the read-only **`Viewer`** role (plus read-only RBAC permissions for datasources and alerting provisioning if restricted beyond `Viewer`).

| Env var (`cmd/collector`) | Required | Behavior |
| --- | --- | --- |
| `<targets[].token_env>` (e.g., `GRAFANA_TOKEN`) | Yes | Supplies the Grafana Service Account Bearer token for that target. Secrets travel only by env var name, never inline in config. An unset or empty value fails source construction before any HTTP request. |
| `ESHU_GRAFANA_COLLECTOR_INSTANCE_ID` | No | Pins the process to one collector instance ID. When set, claims for a different `claim.instance_id` fail terminally. When unset, `Handler` falls back to `claim.instance_id` (failing terminally only if both are blank). |

When embedding the `grafana` package directly in Go, no environment variables are read; pass the resolved Bearer token string in `TargetConfig.Token`.

## Activation config (`config` object)

`collector.ParseSettings` decodes the request `config` object with unknown fields rejected (`DisallowUnknownFields`). Top-level `provider` and `scope_id` envelope keys are accepted alongside `targets`.

### `host_scope_cursor` (host scope cursor, Class D content digest)

The host may inject `config.host_scope_cursor` holding the cursor this collector stored on an earlier claim. Grafana's `/api/search` returns no per-dashboard `version`, so the cursor is a canonical content digest: `cursor_value` is the `generation.freshness_hint` (`grafana_observed_metadata:<sha256>`) computed over every emitted fact, excluding run-scoped generation IDs and wall-clock observation timestamps. The key is stripped before strict config decoding, so every other unknown key still fails closed. A malformed or wire-oversized cursor within the 1 MiB stdin request cap (`MaxRequestBytes`) never fails the claim: it is ignored, the claim collects in full and re-arms the cursor, and one bounded `scope_cursor` / `ignored_invalid` line goes to stderr.

Cursor metadata on a clean advance carries only `config_fingerprint`, `digest_version` (`grafana-cursor-v1`), and `full_at`. `config_fingerprint` is the SHA-256 of the effective non-secret target config (collector instance, provider, scope, instance ID, sanitized base URL, limits, concurrency, `stale_after`, sorted `declared_uids`, `observed_only_hint`). It never covers the token or URL userinfo, query, or fragment, so token rotation does not force a full collection and no secret reaches cursor state.

Informational domain-only warnings (`stale` from `stale_after` and `manual_provider_resource` from `observed_only_hint`) emitted during a complete, non-partial scan are covered by `contentFreshnessHint` and are **not** treated as collection degradation: targets with `stale_after` still advance and reach `unchanged` when nothing changes, while any change in stale or manual-resource warnings moves the digest and triggers a full emit. Every other warning kind (`permission_hidden`, `rate_limited`, `unsupported`, `partial`, `truncated`, or any missing/unrecognized `warning_kind`), any `partial` or `failure` status, or any status warning/count not strictly accounted for by those informational warning facts fails closed as degraded.

On any committed `partial` result or degraded `complete` result (or missing/unusable digest), the collector does **not** emit `{"hold": true}`: because both `partial` and degraded `complete` commits overwrite `ingestion_scopes.active_generation_id`, holding the prior clean digest in `collector_scope_cursors` would let a subsequent clean recovery match the stale digest and return `unchanged`, stranding the graph on degraded evidence for up to 24h. Instead, the collector emits an explicit unconfirmed sentinel advance (`{"cursor_value": "grafana-unconfirmed"}` with `hold: false` and `etag`, `serial`, `watermark_at`, and `metadata` omitted) and never copies a stale clean digest into `generation.freshness_hint`. A stored `grafana-unconfirmed` cursor can never match a subsequent claim as `unchanged` (even if the next claim is also degraded): the next clean claim misses with stderr reason `"other"` (logical reason `unconfirmed`), emits in full, and re-arms the cursor.

| Collection outcome | Result | `cursor` | stderr `cursor_decision` (and `reason`) |
| --- | --- | --- | --- |
| Clean (or informational `stale` / `manual_provider_resource` warnings only); no usable cursor | `complete`, full facts | advance to the digest | `miss` (omitted) |
| Clean; prior stored cursor is `grafana-unconfirmed` | `complete`, full facts | advance to the digest | `miss` (`other`) |
| Clean; guards differ | `complete`, full facts | advance | `miss` (`other`) |
| Clean; `full_at` missing or at least 24h old | `complete`, full facts | advance, `full_at` reset | `backstop_forced` (`other`) |
| Clean; digest differs (dashboard, rule, contact point, alert, or informational warning changed, added, or deleted) | `complete`, full facts | advance | `advanced` (`other`) |
| Clean; digest, guards, and age cap all match | `unchanged`, zero facts, one `progress` status | preserved, original `full_at` kept | `unchanged` (omitted) |
| `partial`, truncated read, API/coverage-loss or unrecognized/unrepresented warning, or unusable digest | `partial` or `complete` with facts | `{"cursor_value": "grafana-unconfirmed"}` (sentinel advance, no metadata) | `advanced` (`other`) (or `ignored_invalid` with its `InvalidReason*` token if the injected cursor was malformed) |
| `retryable` or `terminal` | failure result | never emitted | none (or `ignored_invalid` with its `InvalidReason*` token if an injected `host_scope_cursor` was malformed before the failure) |

Under `eshu-sdk/collector/scopecursor` `v0.6.0`, `scopecursor.LogDecisionContext` preserves only the SDK `InvalidReason*` tokens (`not_object`, `decode_failed`, `bounds_exceeded`, `invalid_timestamp`, `invalid_metadata`) on `scope_cursor` stderr records; all non-`InvalidReason*` cursor reasons (`unconfirmed`, `guard_mismatch`, `age_cap`, `content_changed`) normalize to `"other"`.

Active alerts and informational warnings are part of the digest, so a scope with firing or pending alerts or changing staleness changes digest and collects in full; the 24-hour age cap bounds how long an unchanged result can stand in for a full emit.

### `targets[]` fields

| JSON / YAML key | Type | Default | Description |
| --- | --- | --- | --- |
| `provider` | string | `"grafana"` | Must be empty or `"grafana"`; any other value fails validation. |
| `scope_id` | string | required | Scope identifier matched against `claim.scope.id`. Must be unique across enabled targets. Unconfigured claim scopes return a retryable failure. |
| `instance_id` | string | required | Recorded as the fact source instance ID. Keep stable to preserve fact keys. |
| `base_url` | string | required | Grafana origin URL (trailing slashes trimmed; userinfo rejected). Requires `https://` for all non-loopback hosts; `http://` is permitted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`, e.g., local development or a loopback sidecar proxy). |
| `token_env` | string | required | Name of the environment variable holding the Grafana Bearer token (for example `GRAFANA_TOKEN`). |
| `resource_limit` | int | `100` | Maximum records per resource class (`0` uses `100`; maximum `10000`). Exceeding the cap emits a `truncated` coverage warning and `partial` result. |
| `max_search_pages` | int | `10` | Maximum `/api/search` pages fetched per target (`0` uses `10`; maximum `100`). Exhausting the cap emits a `truncated` warning. |
| `dashboard_concurrency` | int | `5` | Worker pool size for `/api/dashboards/uid/{uid}` and `/api/folders/{uid}` detail fetches (`0` uses `5`; maximum `16`). |
| `stale_after` | duration string | none | Go duration string (for example `"30m"` or `"24h"`). Dashboards, folders, and rules older than this window are marked stale with a `stale` warning. Invalid durations fail closed. |
| `enabled` | bool | `true` | Disabled targets are dropped before duplicate checks and client construction. At least one target must be enabled. |
| `declared_uids` | string[] | empty | UIDs declared elsewhere (for example GitOps). Matching live resources get `matched_declared`; others stay `not_compared`. |
| `observed_only_hint` | bool | `false` | When true, unmatched live resources are flagged `ManuallyCreated` with drift reason `manual_provider_resource`. |

## Go API: `SourceConfig`

| Field | Description |
| --- | --- |
| `CollectorInstanceID` | Required. Stamped into fact payloads; every claim's `InstanceID` must match it. |
| `Targets` | Slice of `grafana.TargetConfig`. At least one target must have `Enabled: true`. |
| `ClientFactory` | Optional. Nil selects `grafana.NewHTTPClient` per target. Set to inject a fake `EvidenceClient` in tests. |
| `Now` | Optional clock override. Nil selects `time.Now`. |
| `Metrics` | Optional `MetricsRecorder`. Use `grafana.DiscardMetrics()` for a no-op recorder. |

## Go API: `TargetConfig`

Scope and instance IDs are part of stable fact keys; keep them unchanged for the same Grafana instance.

| Field | Description |
| --- | --- |
| `Provider` | Empty or `"grafana"`. |
| `ScopeID` | Required. Unique across enabled targets; unmatched claim scopes return a retryable failure. |
| `InstanceID` | Required. Recorded as the fact source instance. |
| `BaseURL` | Required. Grafana origin URL (trailing slashes trimmed; embedded userinfo rejected). Requires `https://` for all non-loopback hosts; `http://` is permitted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`). |
| `Token` | Required. The resolved Bearer token string (not an env var name). Empty tokens fail validation. |
| `ResourceLimit` | Per-class record cap (`0` -> `100`, max `10000`). |
| `MaxSearchPages` | `/api/search` page cap (`0` -> `10`, max `100`). |
| `DashboardConcurrency` | Detail-fetch concurrency (`0` -> `5`, max `16`). |
| `StaleAfter` | `time.Duration` freshness threshold; zero disables staleness checks. |
| `Enabled` | Disabled targets are ignored before client construction. |
| `DeclaredUIDs` | `map[string]struct{}` of declared UIDs for `matched_declared` tagging. |
| `ObservedOnlyHint` | Flags unmatched live resources as `ManuallyCreated`. |

## Exported API summary

| Symbol | Purpose |
| --- | --- |
| `collector.ParseRequest(r)` | Decodes and validates one `collector-sdk/v1alpha1` stdin request (capped at 1 MiB, unknown fields rejected). |
| `collector.ParseSettings(raw, scopeID, getenv)` | Validates activation config and resolves `token_env` via `getenv`. |
| `collector.Handler.Handle(ctx, req)` | Runs one decoded request end to end and returns an SDK `collector.Result`. |
| `grafana.NewClaimedSource(SourceConfig)` | Validates config and builds a claim-driven Grafana source. |
| `ClaimedSource.Collect(ctx, claim, grant)` | Checks any delivered grant, validates the claim, fetches bounded metadata, and returns a `collector.Result` or classified `transport.ProviderFailure`. |
| `grafana.NewHTTPClient(HTTPClientConfig)` | Built-in bounded REST client sending `Authorization: Bearer <token>` across the eight GET endpoints in [Facts](facts.md). |
| `grafana.EvidenceClient` | Interface (`CollectObservedMetadata`) for faking provider reads in tests. |
| `grafana.MetricsRecorder` / `grafana.DiscardMetrics()` | Telemetry hook and no-op implementation. |
| `grafana.New*Envelope` | Fact envelope constructors for the six emitted kinds. |
| `grafana.SchemaVersionForKind` / `grafana.CheckSchemaVersion` | Enforce the locked `1.0.0` schema map for emitted kinds. |
| `grant.Check(g, now)` / `grant.CoveredKinds()` / `grant.ErrDenied` | Emission-edge grant check, allowed kind set copy, and sentinel denial error. |
