# Operations guide

Operational notes for running `eshu-collector-grafana` under the Eshu
extension host. Setup and authentication live in the
[usage guide](usage.md); field tables live in
[Configuration](../reference/configuration.md).

## Signal map

One claim produces exactly one JSON result on stdout. Everything else is
telemetry, documented in the [telemetry reference](../reference/telemetry.md):

- **stdout**: one `collector.Result` (with live `Result.Telemetry` deltas
  and the optional top-level `cursor` object). Never parse logs from here.
- **stderr**: canonical JSON log lines (`service_name:
  eshu-collector-grafana`, joined `trace_id`) plus bounded `scope_cursor`
  decision lines. Ship stderr to your log stack as-is.
- **Metrics**: the host replays `Result.Telemetry` counters and histograms
  (`eshu_dp_grafana_*`); alert on `fetch_total` by `status_class` and on a
  rising `rate_limited_total` or `retries_total`.
- **Traces**: `grafana.observe` joins the host trace; `grafana.fetch`
  covers the provider read. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to export;
  export is bounded at 500 ms and never fails a claim.

## Transport security (HTTPS rollout)

`base_url` requires `https://` for all non-loopback hosts. Cleartext `http://`
is permitted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`), such
as local development or a loopback TLS-terminating sidecar proxy. Before
upgrading an existing deployment that points at a non-loopback `http://`
endpoint, switch `targets[].base_url` to `https://` (or route through a
loopback sidecar proxy) so client construction does not fail closed.

## Triage

- **Terminal `auth_denied`**: the Grafana token is missing, expired, or
  lacks read scope. Rotate the Service Account token named by `token_env`.
- **Partial results**: check `observability.coverage_warning` facts and
  `eshu_dp_grafana_fetch_total{status_class}` for pressure on individual
  endpoints. `status_class` is a closed set — `success`, `retryable`,
  `rate_limited`, `auth_denied`, `terminal`, or `unknown` — never a raw
  HTTP status code.
- **Cursor surprises**: grep stderr for `"event":"scope_cursor"`; see the
  cursor contract in [Architecture](../architecture/README.md). An
  `ignored_invalid` line means the host-injected cursor was unusable and
  the claim ran a full scan on purpose.
- **Missing telemetry**: telemetry is non-fatal by design. A result
  without `telemetry` plus a `collector.telemetry_bootstrap_failed` or
  `collector.telemetry_collect_failed` stderr line points at OTLP/env
  misconfiguration, not at Grafana.

## Versioning

`manifest.yaml` `metadata.version`, `grant.Version`, and the OTEL
`service.version` move together. SDK pins are listed in
[Facts](../reference/facts.md).
