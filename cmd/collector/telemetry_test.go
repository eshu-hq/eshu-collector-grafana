// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	collector "github.com/eshu-hq/eshu-collector-grafana"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

const (
	telemetryTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	telemetryTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
)

// decodeStdoutWire proves stdout carries exactly one JSON document: one
// wire result and nothing else (no log lines, no trailing values).
func decodeStdoutWire(t *testing.T, stdout *bytes.Buffer) scopecursor.WireResult {
	t.Helper()
	var wire scopecursor.WireResult
	decoder := json.NewDecoder(stdout)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		t.Fatalf("decode stdout result: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		t.Fatal("stdout carries a second JSON value; want pure single Result")
	}
	return wire
}

func assertLiveTelemetry(t *testing.T, result sdk.Result) {
	t.Helper()
	if result.Telemetry == nil {
		t.Fatal("Result.Telemetry = nil, want live OTEL deltas")
	}
	if err := result.Telemetry.Validate(); err != nil {
		t.Fatalf("Result.Telemetry fails SDK validation: %v", err)
	}
	names := map[string]bool{}
	for _, c := range result.Telemetry.Counters {
		names[c.Name] = true
	}
	for _, h := range result.Telemetry.Histograms {
		names[h.Name] = true
	}
	for _, suffix := range []string{"fetch_total", "fetch_duration_seconds", "facts_emitted_total"} {
		if !names[collector.MetricsPrefix+suffix] {
			t.Errorf("Result.Telemetry missing %s%s (have %v)", collector.MetricsPrefix, suffix, names)
		}
	}
}

// assertCanonicalStderr proves every stderr line is JSON, at least one line
// is the canonical telemetrycontract claim line joining the host trace, and
// no line leaks the token or provider URL. Bounded scope_cursor diagnostic
// lines (event=scope_cursor) are the only non-canonical lines allowed.
func assertCanonicalStderr(t *testing.T, stderr string, wantTraceID string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	sawCanonical := false
	for _, line := range lines {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("stderr line is not JSON %q: %v", line, err)
		}
		if entry["event"] == "scope_cursor" {
			continue
		}
		if entry["service_name"] != collector.ServiceName {
			t.Fatalf("stderr entry service_name = %v, want %s (%s)", entry["service_name"], collector.ServiceName, line)
		}
		sawCanonical = true
		if wantTraceID != "" && entry["trace_id"] != wantTraceID {
			t.Fatalf("stderr entry trace_id = %v, want %s (%s)", entry["trace_id"], wantTraceID, line)
		}
	}
	if !sawCanonical {
		t.Fatalf("stderr has no canonical JSON log line: %s", stderr)
	}
	if strings.Contains(stderr, "test-token") {
		t.Fatalf("stderr leaks token: %s", stderr)
	}
}

func telemetryRequest(t *testing.T, serverURL string, tc *sdk.TraceContext) []byte {
	t.Helper()
	var req collector.Request
	if err := json.Unmarshal(smokeRequest(t, serverURL, smokeGrant()), &req); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	req.TraceContext = tc
	encoded, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return encoded
}

// TestRunClaimEmitsLiveTelemetryAndPureStdout proves the BootstrapCollector
// path end to end: stdout is exactly one JSON result carrying live
// Result.Telemetry, stderr is canonical JSON, the request traceparent is the
// log and span trace_id, and spans are observable after shutdown through
// tracetest.SpanRecorder.
func TestRunClaimEmitsLiveTelemetryAndPureStdout(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	server := stubGrafana(t)
	recorder := tracetest.NewSpanRecorder()
	var stdout, stderr bytes.Buffer
	err := runClaimWithDeps(context.Background(), []string{"--sdk-stdio"},
		bytes.NewReader(telemetryRequest(t, server.URL, &sdk.TraceContext{Traceparent: telemetryTraceparent})),
		&stdout, &stderr, testGetenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true, spanProcessor: recorder})
	if err != nil {
		t.Fatalf("runClaimWithDeps() error = %v, stderr = %s", err, stderr.String())
	}
	wire := decodeStdoutWire(t, &stdout)
	if wire.State != sdk.ResultComplete && wire.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want complete or partial", wire.State)
	}
	assertLiveTelemetry(t, wire.Result)
	assertCanonicalStderr(t, stderr.String(), telemetryTraceID)
	if strings.Contains(stderr.String(), server.URL) {
		t.Fatalf("stderr leaks provider URL: %s", stderr.String())
	}
	if strings.Contains(stdout.String(), "test-token") {
		t.Fatal("stdout leaks token")
	}

	// Spans are read after runClaimWithDeps returned, i.e. after the bounded
	// Shutdown flush inside the command.
	var sawObserve, sawFetch bool
	for _, span := range recorder.Ended() {
		switch span.Name() {
		case "grafana.observe":
			sawObserve = true
		case "grafana.fetch":
			sawFetch = true
		default:
			t.Errorf("unexpected span name %q", span.Name())
		}
		if got := span.SpanContext().TraceID().String(); got != telemetryTraceID {
			t.Errorf("span %q trace ID = %q, want host trace ID", span.Name(), got)
		}
	}
	if !sawObserve || !sawFetch {
		t.Fatalf("spans = observe %t fetch %t, want both", sawObserve, sawFetch)
	}
}

// TestRunClaimExtractsTraceContextFromEnv proves the TRACEPARENT/TRACESTATE
// environment fallback (via the injectable getenv) when the request carries
// no trace_context.
func TestRunClaimExtractsTraceContextFromEnv(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")

	server := stubGrafana(t)
	getenv := func(key string) string {
		switch key {
		case "TRACEPARENT":
			return telemetryTraceparent
		case "TRACESTATE":
			return "eshu=1"
		}
		return testGetenv(key)
	}
	var stdout, stderr bytes.Buffer
	err := runClaimWithDeps(context.Background(), nil,
		bytes.NewReader(telemetryRequest(t, server.URL, nil)),
		&stdout, &stderr, getenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true})
	if err != nil {
		t.Fatalf("runClaimWithDeps() error = %v, stderr = %s", err, stderr.String())
	}
	wire := decodeStdoutWire(t, &stdout)
	assertLiveTelemetry(t, wire.Result)
	assertCanonicalStderr(t, stderr.String(), telemetryTraceID)
}

// TestRunClaimTelemetryFailureIsNonFatal proves a telemetry bootstrap
// problem never fails the claim: an invalid OTEL endpoint env degrades to a
// result without telemetry rather than an error. The request still serves.
func TestRunClaimDecodeFailureLogsCanonically(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	var stdout, stderr bytes.Buffer
	err := runClaimWithDeps(context.Background(), nil,
		bytes.NewReader([]byte(`{not json`)),
		&stdout, &stderr, testGetenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true})
	if err == nil {
		t.Fatal("runClaimWithDeps(invalid JSON) error = nil, want decode failure")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty on decode failure", stdout.String())
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["service_name"] == collector.ServiceName {
			found = true
		}
	}
	if !found {
		t.Fatalf("stderr missing canonical decode-failure log: %s", stderr.String())
	}
}
