# Telemetry reference

`cmd/collector` runs every claim through `BootstrapCollector` from
`github.com/eshu-hq/eshu-sdk/otel` (v0.1.0). The bootstrap gives the
short-lived `--sdk-stdio` process three live signals while stdout stays
exactly one JSON `collector.Result` (plus the optional top-level `cursor`
object from the scope-cursor wire):

- **Metrics** recorded on `rt.Meter` instruments and relayed to the host in
  `sdk.Result.Telemetry` after the claim (`rt.CollectTelemetry`).
- **Spans** created through `rt.Tracer` and flushed through bounded OTLP
  export at shutdown (SDK default cap: 500 ms, non-fatal).
- **Logs** written by the canonical `telemetrycontract` logger
  (`rt.Logger`, built with `telemetrycontract.NewLoggerWithWriter`, the
  writer form of `telemetrycontract.NewLogger`) as JSON on stderr only.

Telemetry is strictly non-fatal. A bootstrap or metric-collection failure
degrades to a result without `Result.Telemetry` and never fails the claim.

## Metrics

All instruments carry the manifest prefix `eshu_dp_grafana_`
(`telemetry.metricsPrefix` in `manifest.yaml`, `collector.MetricsPrefix`,
and `grafana.MetricsPrefix` must agree; the manifest test enforces it).
`ConvertResourceMetrics` exports counters and histograms only, so fetch
latency is a histogram and every other signal is a counter. The handler
builds a per-claim `grafana.NewOTELMetricsRecorder` from `rt.Meter` in
place of `grafana.DiscardMetrics()`; library callers without a meter keep
the discard path.

| Instrument | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `eshu_dp_grafana_fetch_total` | counter | `provider`, `status_class` | Bounded Grafana provider fetches |
| `eshu_dp_grafana_fetch_duration_seconds` | histogram | `provider`, `status_class` | Provider fetch latency in seconds |
| `eshu_dp_grafana_rate_limited_total` | counter | `provider` | Provider-throttled requests |
| `eshu_dp_grafana_facts_emitted_total` | counter | `provider`, `kind` | Facts emitted by fact kind |
| `eshu_dp_grafana_redactions_total` | counter | `provider` | Metadata-only redactions applied |
| `eshu_dp_grafana_retries_total` | counter | `provider` | Provider request retries |

Label values pass through closed-set allowlists — `provider` is only
`grafana`, `status_class` is only `success`, `retryable`, `rate_limited`,
`auth_denied`, or `terminal`, and `kind` is only one of the six emitted
fact kinds — and record anything else as `unknown`. No URL, token,
tenant, or provider body can become a series label. The
`fetch_duration_seconds` histogram uses explicit second boundaries
(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60).

## Spans

| Span | Parent | Attributes |
| --- | --- | --- |
| `grafana.observe` | host trace context (remote) | `collector_kind`, `state`, `failure_class`, `fact_count` |
| `grafana.fetch` | `grafana.observe` | `collector_kind`, `fact_count` |

Attributes are a closed set of bounded tokens plus counts. Span status is
`Error` with the bounded failure class when the claim carries one, `Ok`
otherwise. Tests verify ended spans through `tracetest.SpanRecorder`
after shutdown, which is when the SDK guarantees observability.

## W3C trace propagation

`BootstrapCollector` extracts the host span in this order:

1. `trace_context.traceparent` / `trace_context.tracestate` on the request
   (`Request.TraceContext`, forwarded by `Request.SDKRequest()`).
2. The `TRACEPARENT` / `TRACESTATE` environment variables, read through
   the command's injectable `getenv` when the request carries no
   `trace_context` (legacy `v1alpha1` hosts propagate this way); the SDK
   also falls back to the process environment itself.

The extracted context is the parent of `grafana.observe` and the
`trace_id` on every canonical log line for the claim.

## Logs

Every claim emits bounded canonical JSON lines on stderr through
`rt.Logger`: one `grafana claim handled` line from the handler (state,
failure class, fact count, duration) and one `collector claim completed`
summary from the command. Operational errors log canonical error lines with
a dedicated closed-set `reason` per `event_name` (`collector.seed_failed` →
`seed_failed`, `collector.decode_request_failed` → `invalid_json` /
`oversize_request` / `unsupported_protocol` / `invalid_claim`,
`collector.telemetry_bootstrap_failed` → `invalid_otlp_config`,
`collector.telemetry_collect_failed` → `telemetry_collect_failed`,
`collector.telemetry_invalid` → `telemetry_invalid`, and
`collector.write_result_failed` → `write_result_failed`) and never echo raw
error strings or untrusted input. Bounded `scope_cursor` diagnostic lines
(`event: scope_cursor`) are also emitted through `rt.Logger` via
`scopecursor.LogDecisionContext` as canonical JSON on stderr, never touching
stdout.

## Environment variables

| Variable | Effect |
| --- | --- |
| `TRACEPARENT`, `TRACESTATE` | W3C trace context fallback when the request has no `trace_context` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Enables bounded OTLP span export (SDK `BootstrapCollector`) |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` or `http/protobuf` for the OTLP exporter |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` disables TLS for a bare `host:port` OTLP endpoint (an `http://` endpoint is always insecure) |
| `OTEL_SERVICE_NAME` and related SDK vars | Not used to name this collector: `service.name` (`eshu-collector-grafana`) and `service.version` (grant/manifest version) come from the command's `BootstrapCollector` config, not from `OTEL_SERVICE_NAME` |

## Redaction guarantees

Telemetry carries counts and closed-set tokens only. Tokens, base URLs,
provider bodies, dashboard contents, and cursor values never appear in
metric labels, span attributes, or log fields; the telemetry tests assert
the token and provider URL are absent from spans, logs, and stdout. Fact
payload redaction is unchanged; see [Facts](facts.md).

## Library wiring

Go hosts that embed the handler can bind the same signals:

```go
handler := collector.Handler{
    Meter:  rt.Meter(""),
    Tracer: rt.Tracer(""),
    Logger: rt.Logger,
}
```

`Meter` swaps `DiscardMetrics` for the live OTEL recorder, `Tracer` emits
the two bounded spans, and `Logger` receives one canonical line per claim.
All three are optional and nil-safe. See the
[operations guide](../guides/operations.md) for runbook usage.
