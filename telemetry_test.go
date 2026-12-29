// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/transport"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
)

const (
	testTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	testTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
)

// TestBootstrapExtractsTraceContextFromRequest proves the W3C traceparent on
// req.TraceContext becomes the active remote span context.
func TestBootstrapExtractsTraceContextFromRequest(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	req := Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          testConfig(),
		TraceContext:    &sdk.TraceContext{Traceparent: testTraceparent, Tracestate: "eshu=1"},
	}
	var logBuf bytes.Buffer
	ctx, rt, err := sdkotel.BootstrapCollector(context.Background(), sdkotel.CollectorConfig{
		ServiceName:            ServiceName,
		LogWriter:              &logBuf,
		DisableGlobalProviders: true,
	}, req.SDKRequest())
	if err != nil {
		t.Fatalf("BootstrapCollector() error = %v", err)
	}
	t.Cleanup(func() { _ = rt.Shutdown(context.Background()) })

	sc := trace.SpanContextFromContext(ctx)
	if got := sc.TraceID().String(); got != testTraceID {
		t.Fatalf("extracted trace ID = %q, want request traceparent trace ID", got)
	}
	if !sc.IsRemote() {
		t.Fatal("extracted span context should be remote")
	}
}

// TestBootstrapExtractsTraceContextFromEnv proves the TRACEPARENT/TRACESTATE
// environment fallback when the request carries no trace_context.
func TestBootstrapExtractsTraceContextFromEnv(t *testing.T) {
	t.Setenv("TRACEPARENT", testTraceparent)
	t.Setenv("TRACESTATE", "eshu=1")

	var logBuf bytes.Buffer
	ctx, rt, err := sdkotel.BootstrapCollector(context.Background(), sdkotel.CollectorConfig{
		ServiceName:            ServiceName,
		LogWriter:              &logBuf,
		DisableGlobalProviders: true,
	}, Request{Claim: testClaim()}.SDKRequest())
	if err != nil {
		t.Fatalf("BootstrapCollector() error = %v", err)
	}
	t.Cleanup(func() { _ = rt.Shutdown(context.Background()) })

	if got := trace.SpanContextFromContext(ctx).TraceID().String(); got != testTraceID {
		t.Fatalf("env-extracted trace ID = %q, want TRACEPARENT trace ID", got)
	}
}

// TestHandlerEmitsLiveTelemetryAndBoundedSpans proves Handle records live
// eshu_dp_grafana_* deltas on the BootstrapCollector meter and emits bounded
// grafana.observe/grafana.fetch spans joining the host trace. Spans are read
// from a tracetest.SpanRecorder after Shutdown, per the SDK guidance that
// ended spans are only guaranteed observable post-shutdown.
func TestHandlerEmitsLiveTelemetryAndBoundedSpans(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	recorder := tracetest.NewSpanRecorder()
	var logBuf bytes.Buffer
	req := Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          testConfig(),
		Grant:           testGrant(),
		TraceContext:    &sdk.TraceContext{Traceparent: testTraceparent},
	}
	ctx, rt, err := sdkotel.BootstrapCollector(context.Background(), sdkotel.CollectorConfig{
		ServiceName:            ServiceName,
		LogWriter:              &logBuf,
		DisableGlobalProviders: true,
	}, req.SDKRequest())
	if err != nil {
		t.Fatalf("BootstrapCollector() error = %v", err)
	}
	rt.TracerProvider.RegisterSpanProcessor(recorder)

	snapshot := stubSnapshot()
	snapshot.Stats.Redactions = 1
	handler := Handler{
		Getenv: testEnv,
		Now:    func() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return stubEvidenceClient{result: snapshot}, nil
		},
		Meter:  rt.Meter(""),
		Tracer: rt.Tracer(""),
		Logger: rt.Logger,
	}
	result := handler.Handle(ctx, req)
	if result.State != sdk.ResultComplete && result.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want complete or partial", result.State)
	}

	tel, err := rt.CollectTelemetry(ctx)
	if err != nil {
		t.Fatalf("CollectTelemetry() error = %v", err)
	}
	if tel == nil {
		t.Fatal("CollectTelemetry() = nil, want live deltas in Result.Telemetry")
	}
	result.Telemetry = tel
	if err := result.Telemetry.Validate(); err != nil {
		t.Fatalf("Result.Telemetry fails SDK validation: %v", err)
	}
	names := map[string]bool{}
	for _, c := range tel.Counters {
		names[c.Name] = true
	}
	for _, h := range tel.Histograms {
		names[h.Name] = true
	}
	for _, suffix := range []string{"fetch_total", "fetch_duration_seconds", "facts_emitted_total", "redactions_total"} {
		if !names[MetricsPrefix+suffix] {
			t.Errorf("Result.Telemetry missing %s%s (have %v)", MetricsPrefix, suffix, names)
		}
	}

	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	spans := recorder.Ended()
	var sawObserve, sawFetch bool
	for _, span := range spans {
		switch span.Name() {
		case "grafana.observe":
			sawObserve = true
		case "grafana.fetch":
			sawFetch = true
		default:
			t.Errorf("unexpected span name %q", span.Name())
		}
		if got := span.SpanContext().TraceID().String(); got != testTraceID {
			t.Errorf("span %q trace ID = %q, want host traceparent trace ID", span.Name(), got)
		}
		for _, kv := range span.Attributes() {
			switch string(kv.Key) {
			case "collector_kind", "state", "failure_class", "fact_count":
			default:
				t.Errorf("span %q carries unapproved attribute %q", span.Name(), kv.Key)
			}
		}
		attrs, err := json.Marshal(span.Attributes())
		if err != nil {
			t.Fatalf("marshal span attributes: %v", err)
		}
		if strings.Contains(string(attrs), "test-token") || strings.Contains(string(attrs), "example.test") {
			t.Errorf("span %q leaks token or URL: %s", span.Name(), attrs)
		}
	}
	if !sawObserve || !sawFetch {
		t.Fatalf("spans = observe %t fetch %t, want both", sawObserve, sawFetch)
	}

	// Canonical stderr JSON: the Handler claim line joins the host trace and
	// never carries the token or provider URL.
	if strings.Contains(logBuf.String(), "test-token") || strings.Contains(logBuf.String(), "example.test") {
		t.Fatalf("stderr logs leak token or URL: %s", logBuf.String())
	}
	sawClaimLog := false
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("stderr line is not canonical JSON %q: %v", line, err)
		}
		if entry["service_name"] != ServiceName {
			t.Fatalf("stderr entry service_name = %v, want %s (%s)", entry["service_name"], ServiceName, line)
		}
		if entry["msg"] == "grafana claim handled" || entry["message"] == "grafana claim handled" {
			sawClaimLog = true
			if entry["trace_id"] != testTraceID {
				t.Fatalf("claim log trace_id = %v, want host trace ID (%s)", entry["trace_id"], line)
			}
		}
	}
	if !sawClaimLog {
		t.Fatalf("stderr missing canonical claim log line: %s", logBuf.String())
	}
}

// TestHandlerFailureSpansHaveErrorStatus proves both spans carry
// codes.Error on a provider-failure path.
func TestHandlerFailureSpansHaveErrorStatus(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	recorder := tracetest.NewSpanRecorder()
	var logBuf bytes.Buffer
	req := Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          testConfig(),
		Grant:           testGrant(),
		TraceContext:    &sdk.TraceContext{Traceparent: testTraceparent},
	}
	ctx, rt, err := sdkotel.BootstrapCollector(context.Background(), sdkotel.CollectorConfig{
		ServiceName:            ServiceName,
		LogWriter:              &logBuf,
		DisableGlobalProviders: true,
	}, req.SDKRequest())
	if err != nil {
		t.Fatalf("BootstrapCollector() error = %v", err)
	}
	rt.TracerProvider.RegisterSpanProcessor(recorder)
	providerErr := transport.NewProviderFailure("grafana", transport.FailureRetryable, false, context.DeadlineExceeded)
	handler := Handler{
		Getenv: testEnv,
		Now:    func() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return stubEvidenceClient{err: providerErr}, nil
		},
		Meter:  rt.Meter(""),
		Tracer: rt.Tracer(""),
		Logger: rt.Logger,
	}
	result := handler.Handle(ctx, req)
	if result.State != sdk.ResultRetryable {
		t.Fatalf("State = %q, want retryable", result.State)
	}
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	seen := map[string]bool{}
	for _, span := range recorder.Ended() {
		seen[span.Name()] = true
		if span.Status().Code != codes.Error {
			t.Errorf("span %q status = %v, want codes.Error", span.Name(), span.Status().Code)
		}
	}
	if !seen["grafana.observe"] || !seen["grafana.fetch"] {
		t.Fatalf("spans seen = %v, want both grafana.observe and grafana.fetch", seen)
	}
	// Closed-set helpers collapse arbitrary values.
	if got := BoundedResultState(sdk.ResultState("grafana.internal.corp")); got != "unknown" {
		t.Errorf("BoundedResultState(arbitrary) = %q, want unknown", got)
	}
	if got := BoundedFailureClass("glsa_0123456789abcdef"); got != "unknown" {
		t.Errorf("BoundedFailureClass(arbitrary) = %q, want unknown", got)
	}
	if got := BoundedFailureClass(""); got != "none" {
		t.Errorf("BoundedFailureClass(empty) = %q, want none", got)
	}
	if got := BoundedFailureClass(FailureGrantDenied); got != FailureGrantDenied {
		t.Errorf("BoundedFailureClass(grant_denied) = %q, want %q", got, FailureGrantDenied)
	}
}

// TestHandlerWithoutTelemetryKeepsDiscardPath proves the zero-value Handler
// still collects with no meter, tracer, or logger bound.
func TestHandlerWithoutTelemetryKeepsDiscardPath(t *testing.T) {
	t.Parallel()

	handler := Handler{
		Getenv: testEnv,
		Now:    func() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return stubEvidenceClient{result: stubSnapshot()}, nil
		},
		Logger: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
	}
	result := handler.Handle(context.Background(), Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          testConfig(),
		Grant:           testGrant(),
	})
	if len(result.Facts) == 0 {
		t.Fatal("discard-path Handle emitted no facts")
	}
	if result.Telemetry != nil {
		t.Fatalf("discard-path Telemetry = %v, want nil (command attaches it)", result.Telemetry)
	}
}

// TestSDKRequestCarriesTraceContext proves the SDK view forwards trace
// context and claim identity without the grant.
func TestSDKRequestCarriesTraceContext(t *testing.T) {
	t.Parallel()

	req := Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		TraceContext:    &sdk.TraceContext{Traceparent: testTraceparent, Tracestate: "eshu=1"},
	}
	got := req.SDKRequest()
	if got.TraceContext == nil || got.TraceContext.Traceparent != testTraceparent {
		t.Fatalf("SDKRequest().TraceContext = %v, want traceparent forwarded", got.TraceContext)
	}
	if got.Claim.GenerationID != req.Claim.GenerationID {
		t.Fatalf("SDKRequest().Claim = %v, want request claim", got.Claim)
	}
}
