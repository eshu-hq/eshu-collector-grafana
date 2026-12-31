// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// MetricsPrefix is the manifest-declared prefix of every OTEL instrument
// this package records. It must stay in sync with telemetry.metricsPrefix
// in manifest.yaml and collector.MetricsPrefix.
const MetricsPrefix = "eshu_dp_grafana_"

// OTELMetricsRecorder adapts MetricsRecorder onto OpenTelemetry instruments
// under MetricsPrefix so the command's BootstrapCollector runtime relays
// live deltas in sdk.Result.Telemetry. ConvertResourceMetrics exports
// counters and histograms only, so fetch latency is a histogram and every
// other signal is a counter. Label values pass through closed-set
// allowlists (BoundedProvider, BoundedStatusClass, BoundedFactKind), so a
// hostile provider, status, or kind string can never inject an unbounded
// or leaky series label; no URL, token, or provider body is ever
// recorded. Each recording method takes the caller's context directly, so
// the recorder carries no per-call state and needs no internal locking
// beyond the OTEL SDK's own.
type OTELMetricsRecorder struct {
	fetchTotal   otelmetric.Int64Counter
	fetchSeconds otelmetric.Float64Histogram
	rateLimited  otelmetric.Int64Counter
	factsEmitted otelmetric.Int64Counter
	redactions   otelmetric.Int64Counter
	retries      otelmetric.Int64Counter
}

// NewOTELMetricsRecorder creates the eshu_dp_grafana_* instruments on meter.
// A nil meter is an error.
func NewOTELMetricsRecorder(meter otelmetric.Meter) (*OTELMetricsRecorder, error) {
	if meter == nil {
		return nil, fmt.Errorf("grafana: OTEL metrics recorder requires a non-nil Meter")
	}
	r := &OTELMetricsRecorder{}
	var err error
	if r.fetchTotal, err = meter.Int64Counter(MetricsPrefix+"fetch_total",
		otelmetric.WithDescription("Bounded Grafana provider fetches by provider and status class."), otelmetric.WithUnit("{fetch}")); err != nil {
		return nil, fmt.Errorf("grafana: create fetch_total instrument: %w", err)
	}
	if r.fetchSeconds, err = meter.Float64Histogram(MetricsPrefix+"fetch_duration_seconds",
		otelmetric.WithDescription("Grafana provider fetch latency in seconds by provider and status class."), otelmetric.WithUnit("s"),
		otelmetric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60)); err != nil {
		return nil, fmt.Errorf("grafana: create fetch_duration_seconds instrument: %w", err)
	}
	if r.rateLimited, err = meter.Int64Counter(MetricsPrefix+"rate_limited_total",
		otelmetric.WithDescription("Grafana provider requests throttled by the provider."), otelmetric.WithUnit("{request}")); err != nil {
		return nil, fmt.Errorf("grafana: create rate_limited_total instrument: %w", err)
	}
	if r.factsEmitted, err = meter.Int64Counter(MetricsPrefix+"facts_emitted_total",
		otelmetric.WithDescription("Grafana facts emitted by provider and fact kind."), otelmetric.WithUnit("{fact}")); err != nil {
		return nil, fmt.Errorf("grafana: create facts_emitted_total instrument: %w", err)
	}
	if r.redactions, err = meter.Int64Counter(MetricsPrefix+"redactions_total",
		otelmetric.WithDescription("Metadata-only redactions applied to Grafana evidence."), otelmetric.WithUnit("{redaction}")); err != nil {
		return nil, fmt.Errorf("grafana: create redactions_total instrument: %w", err)
	}
	if r.retries, err = meter.Int64Counter(MetricsPrefix+"retries_total",
		otelmetric.WithDescription("Grafana provider request retries."), otelmetric.WithUnit("{retry}")); err != nil {
		return nil, fmt.Errorf("grafana: create retries_total instrument: %w", err)
	}
	return r, nil
}

func metricsContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// RecordFetch records one fetch counter delta and its latency histogram.
func (r *OTELMetricsRecorder) RecordFetch(ctx context.Context, provider string, statusClass string, latency time.Duration) {
	if r == nil {
		return
	}
	ctx = metricsContext(ctx)
	attrs := otelmetric.WithAttributes(
		attribute.String("provider", BoundedProvider(provider)),
		attribute.String("status_class", BoundedStatusClass(statusClass)),
	)
	r.fetchTotal.Add(ctx, 1, attrs)
	if latency >= 0 {
		r.fetchSeconds.Record(ctx, latency.Seconds(), attrs)
	}
}

// RecordRateLimited records provider-throttled requests.
func (r *OTELMetricsRecorder) RecordRateLimited(ctx context.Context, provider string, count int) {
	if r == nil || count <= 0 {
		return
	}
	r.rateLimited.Add(metricsContext(ctx), int64(count), otelmetric.WithAttributes(
		attribute.String("provider", BoundedProvider(provider)),
	))
}

// RecordFactsEmitted records emitted facts by kind.
func (r *OTELMetricsRecorder) RecordFactsEmitted(ctx context.Context, provider string, counts map[string]int64) {
	if r == nil {
		return
	}
	ctx = metricsContext(ctx)
	for kind, count := range counts {
		if count <= 0 {
			continue
		}
		r.factsEmitted.Add(ctx, count, otelmetric.WithAttributes(
			attribute.String("provider", BoundedProvider(provider)),
			attribute.String("kind", BoundedFactKind(kind)),
		))
	}
}

// RecordRedactions records metadata-only redactions applied.
func (r *OTELMetricsRecorder) RecordRedactions(ctx context.Context, provider string, count int) {
	if r == nil || count <= 0 {
		return
	}
	r.redactions.Add(metricsContext(ctx), int64(count), otelmetric.WithAttributes(
		attribute.String("provider", BoundedProvider(provider)),
	))
}

// RecordRetries records provider request retries.
func (r *OTELMetricsRecorder) RecordRetries(ctx context.Context, provider string, count int) {
	if r == nil || count <= 0 {
		return
	}
	r.retries.Add(metricsContext(ctx), int64(count), otelmetric.WithAttributes(
		attribute.String("provider", BoundedProvider(provider)),
	))
}

// BoundedProvider maps a provider label onto its closed set: only
// ProviderGrafana survives, everything else records as "unknown".
func BoundedProvider(value string) string {
	if strings.TrimSpace(value) == ProviderGrafana {
		return ProviderGrafana
	}
	return "unknown"
}

// BoundedStatusClass maps a status_class label onto its closed set:
// "success" plus the four failure classes; anything else is "unknown".
func BoundedStatusClass(value string) string {
	switch strings.TrimSpace(value) {
	case "success", FailureRetryable, FailureRateLimited, FailureAuthDenied, FailureTerminal:
		return strings.TrimSpace(value)
	default:
		return "unknown"
	}
}

// BoundedFactKind maps a kind label onto the six emitted fact kinds;
// anything else records as "unknown".
func BoundedFactKind(value string) string {
	switch strings.TrimSpace(value) {
	case KindSourceInstance, KindObservedDashboard, KindObservedRule, KindContactPoint, KindActiveAlert, KindCoverageWarning:
		return strings.TrimSpace(value)
	default:
		return "unknown"
	}
}

// BoundedLabelValue maps a candidate label value onto the bounded token
// charset the SDK Telemetry validator accepts ([a-z0-9_.-], at most 64
// bytes). Anything else records as fallback, so an unexpected value can
// never inject a high-cardinality or leaky series label. Closed-set labels
// use BoundedProvider, BoundedStatusClass, and BoundedFactKind instead.
func BoundedLabelValue(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return fallback
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			continue
		}
		return fallback
	}
	return value
}
