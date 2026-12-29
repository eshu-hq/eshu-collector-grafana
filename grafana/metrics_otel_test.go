// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
)

// TestOTELMetricsRecorderExportsEverySeries proves every eshu_dp_grafana_*
// instrument is exported live through CollectTelemetry with bounded labels.
func TestOTELMetricsRecorderExportsEverySeries(t *testing.T) {
	t.Parallel()

	if _, err := NewOTELMetricsRecorder(nil, context.Background()); err == nil {
		t.Fatal("NewOTELMetricsRecorder(nil) should error")
	}
	var nilRecorder *OTELMetricsRecorder
	nilRecorder.RecordFetch("grafana", "success", time.Millisecond)
	nilRecorder.RecordRateLimited("grafana", 1)
	nilRecorder.RecordFactsEmitted("grafana", map[string]int64{"k": 1})
	nilRecorder.RecordRedactions("grafana", 1)
	nilRecorder.RecordRetries("grafana", 1)

	var logBuf bytes.Buffer
	ctx, rt, err := sdkotel.BootstrapCollector(context.Background(), sdkotel.CollectorConfig{
		ServiceName:            "eshu-collector-grafana",
		LogWriter:              &logBuf,
		DisableGlobalProviders: true,
	}, sdk.Request{})
	if err != nil {
		t.Fatalf("BootstrapCollector() error = %v", err)
	}
	t.Cleanup(func() { _ = rt.Shutdown(context.Background()) })

	recorder, err := NewOTELMetricsRecorder(rt.Meter(""), ctx)
	if err != nil {
		t.Fatalf("NewOTELMetricsRecorder() error = %v", err)
	}
	var nilCtxRecorder *OTELMetricsRecorder
	if nilCtxRecorder, err = NewOTELMetricsRecorder(rt.Meter(""), nil); err != nil || nilCtxRecorder == nil {
		t.Fatalf("NewOTELMetricsRecorder(nil ctx) = %v, %v", nilCtxRecorder, err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorder.RecordFetch("grafana", "success", 25*time.Millisecond)
			recorder.RecordFetch("grafana", "rate_limited", -time.Millisecond)
			recorder.RecordFetch("hostile provider with spaces", "weird status!", time.Millisecond)
		}()
	}
	wg.Wait()

	recorder.RecordFetch("grafana.internal.corp", "success", time.Millisecond)
	recorder.RecordRateLimited("grafana", 2)
	recorder.RecordRateLimited("grafana", 0)
	recorder.RecordFactsEmitted("grafana", map[string]int64{
		"observability.observed_dashboard": 3,
		"observability.observed_rule":      1,
		"bad kind with spaces":             1,
		"custom.kind":                      1,
		"glsa_0123456789abcdef":            1,
		"observability.coverage_warning":   0,
	})
	recorder.RecordRedactions("grafana", 2)
	recorder.RecordRedactions("grafana", -1)
	recorder.RecordRetries("grafana", 1)
	recorder.RecordRetries("grafana", 0)

	tel, err := rt.CollectTelemetry(ctx)
	if err != nil {
		t.Fatalf("CollectTelemetry() error = %v", err)
	}
	if tel == nil {
		t.Fatal("CollectTelemetry() = nil, want live deltas")
	}
	if err := tel.Validate(); err != nil {
		t.Fatalf("telemetry fails SDK validation: %v", err)
	}
	names := map[string]bool{}
	for _, c := range tel.Counters {
		names[c.Name] = true
		if !strings.HasPrefix(c.Name, MetricsPrefix) {
			t.Errorf("counter %q missing manifest prefix", c.Name)
		}
		for key, value := range c.Labels {
			if strings.Contains(value, " ") || strings.Contains(value, "!") {
				t.Errorf("counter %q label %s=%q is unbounded", c.Name, key, value)
			}
		}
	}
	wantBounds := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	for _, h := range tel.Histograms {
		names[h.Name] = true
		if !strings.HasPrefix(h.Name, MetricsPrefix) {
			t.Errorf("histogram %q missing manifest prefix", h.Name)
		}
		if h.Name == MetricsPrefix+"fetch_duration_seconds" {
			if len(h.Bounds) != len(wantBounds) {
				t.Fatalf("fetch_duration_seconds Bounds = %v, want %v", h.Bounds, wantBounds)
			}
			for i := range wantBounds {
				if h.Bounds[i] != wantBounds[i] {
					t.Fatalf("fetch_duration_seconds Bounds = %v, want %v", h.Bounds, wantBounds)
				}
			}
		}
		for key, value := range h.Labels {
			if value == "grafana.internal.corp" || value == "glsa_0123456789abcdef" || value == "custom.kind" {
				t.Errorf("histogram %q label %s=%q leaked arbitrary value, want unknown", h.Name, key, value)
			}
		}
	}
	for _, c := range tel.Counters {
		for key, value := range c.Labels {
			if value == "grafana.internal.corp" || value == "glsa_0123456789abcdef" || value == "custom.kind" {
				t.Errorf("counter %q label %s=%q leaked arbitrary value, want unknown", c.Name, key, value)
			}
		}
	}
	for _, suffix := range []string{
		"fetch_total", "fetch_duration_seconds", "rate_limited_total",
		"facts_emitted_total", "redactions_total", "retries_total",
	} {
		if !names[MetricsPrefix+suffix] {
			t.Errorf("Result.Telemetry missing %s%s (have %v)", MetricsPrefix, suffix, names)
		}
	}
	if MetricsPrefix != "eshu_dp_grafana_" {
		t.Fatalf("MetricsPrefix = %q, want manifest prefix", MetricsPrefix)
	}
}

// TestBoundedClosedSetLabels proves arbitrary [a-z0-9_.-] strings collapse
// to unknown: only explicit closed-set values survive.
func TestBoundedClosedSetLabels(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		ProviderGrafana:         ProviderGrafana,
		"grafana.internal.corp": "unknown",
		"glsa_0123456789abcdef": "unknown",
		"custom.kind":           "unknown",
		"":                      "unknown",
		"has space":             "unknown",
	} {
		if got := BoundedProvider(value); got != want {
			t.Errorf("BoundedProvider(%q) = %q, want %q", value, got, want)
		}
	}
	for value, want := range map[string]string{
		"success":               "success",
		FailureRetryable:        FailureRetryable,
		FailureRateLimited:      FailureRateLimited,
		FailureAuthDenied:       FailureAuthDenied,
		FailureTerminal:         FailureTerminal,
		"grafana.internal.corp": "unknown",
		"glsa_0123456789abcdef": "unknown",
		"custom.kind":           "unknown",
		"403":                   "unknown",
		"":                      "unknown",
	} {
		if got := BoundedStatusClass(value); got != want {
			t.Errorf("BoundedStatusClass(%q) = %q, want %q", value, got, want)
		}
	}
	for value, want := range map[string]string{
		KindSourceInstance:      KindSourceInstance,
		KindObservedDashboard:   KindObservedDashboard,
		KindObservedRule:        KindObservedRule,
		KindContactPoint:        KindContactPoint,
		KindActiveAlert:         KindActiveAlert,
		KindCoverageWarning:     KindCoverageWarning,
		"grafana.internal.corp": "unknown",
		"glsa_0123456789abcdef": "unknown",
		"custom.kind":           "unknown",
		"":                      "unknown",
	} {
		if got := BoundedFactKind(value); got != want {
			t.Errorf("BoundedFactKind(%q) = %q, want %q", value, got, want)
		}
	}
	// BoundedLabelValue stays as the generic charset guard for non-closed calls.
	if got := BoundedLabelValue("https://grafana.example.test/x", "unknown"); got != "unknown" {
		t.Errorf("BoundedLabelValue(url) = %q, want unknown", got)
	}
}
