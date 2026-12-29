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

	recorder.RecordRateLimited("grafana", 2)
	recorder.RecordRateLimited("grafana", 0)
	recorder.RecordFactsEmitted("grafana", map[string]int64{
		"observability.observed_dashboard": 3,
		"observability.observed_rule":      1,
		"bad kind with spaces":             1,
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
	for _, h := range tel.Histograms {
		names[h.Name] = true
		if !strings.HasPrefix(h.Name, MetricsPrefix) {
			t.Errorf("histogram %q missing manifest prefix", h.Name)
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

// TestBoundedLabelValue proves the label bound fails closed to the fallback.
func TestBoundedLabelValue(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"grafana":                        "grafana",
		"observability.observed_rule":    "observability.observed_rule",
		"":                               "unknown",
		"has space":                      "unknown",
		"UPPER":                          "unknown",
		strings.Repeat("a", 65):          "unknown",
		"https://grafana.example.test/x": "unknown",
	} {
		if got := BoundedLabelValue(value, "unknown"); got != want {
			t.Errorf("BoundedLabelValue(%q) = %q, want %q", value, got, want)
		}
	}
}
