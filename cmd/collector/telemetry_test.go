// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/scopecursor"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	collector "github.com/eshu-hq/eshu-collector-grafana"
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

// assertCanonicalStderr proves every stderr line (including scope_cursor
// decisions logged via scopecursor.LogDecisionContext) is canonical
// telemetrycontract JSON joining the host trace, and no line leaks the token
// or provider URL.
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

// TestRunClaimDecodeFailureLogsCanonically proves malformed stdin fails
// the command with one canonical JSON stderr line and empty stdout.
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
	assertStderrEventReason(t, stderr.String(), "collector.decode_request_failed", collector.ReasonInvalidJSON)
}

func assertStderrEventReason(t *testing.T, stderr, wantEvent, wantReason string) {
	t.Helper()
	var matched bool
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("stderr line not JSON %q: %v", line, err)
		}
		if entry["service_name"] == collector.ServiceName && entry["event_name"] == wantEvent {
			if entry["reason"] != wantReason {
				t.Fatalf("event %q reason = %v, want %q (%s)", wantEvent, entry["reason"], wantReason, line)
			}
			matched = true
		}
	}
	if !matched {
		t.Fatalf("stderr missing canonical event %q with reason %q: %s", wantEvent, wantReason, stderr)
	}
}

const canarySecret = "canary-secret-9f8e7d6c5b4a"

func assertNoCanary(t *testing.T, blobs ...string) {
	t.Helper()
	for _, b := range blobs {
		for _, needle := range []string{canarySecret, "grafana.internal.corp", "user:" + canarySecret, canarySecret + "@"} {
			if strings.Contains(b, needle) {
				t.Fatalf("canary %q leaked in %q", needle, b)
			}
		}
	}
}

// TestRunClaimTelemetryFailureIsNonFatal proves a credential-bearing
// malformed OTEL endpoint degrades to a result without telemetry, never
// fails the claim, and never leaks the URL or credential.
func TestRunClaimTelemetryFailureIsNonFatal(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("TRACESTATE", "")
	// Host-empty HTTPS URL with userinfo makes resolveOTLP echo the raw
	// endpoint in its error; our log must keep only the bounded reason.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://user:"+canarySecret+"@")

	server := stubGrafana(t)
	var stdout, stderr bytes.Buffer
	err := runClaimWithDeps(context.Background(), nil,
		bytes.NewReader(telemetryRequest(t, server.URL, nil)),
		&stdout, &stderr, testGetenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true})
	if err != nil {
		t.Fatalf("runClaimWithDeps() error = %v, want non-fatal success; stderr=%s", err, stderr.String())
	}
	stdoutBytes := stdout.Bytes()
	wire := decodeStdoutWire(t, bytes.NewBuffer(append([]byte(nil), stdoutBytes...)))
	if wire.State != sdk.ResultComplete && wire.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want complete or partial", wire.State)
	}
	if wire.Telemetry != nil {
		t.Fatalf("Result.Telemetry = %v, want nil on bootstrap failure", wire.Telemetry)
	}
	assertStderrEventReason(t, stderr.String(), "collector.telemetry_bootstrap_failed", collector.ReasonInvalidOTLPConfig)
	assertStderrScopeCursorDecision(t, stderr.String(), string(scopecursor.DecisionMiss))
	assertNoCanary(t, stderr.String(), string(stdoutBytes))
	if strings.Contains(stderr.String(), "https://") {
		t.Fatalf("stderr leaks OTLP URL: %s", stderr.String())
	}
}

func assertStderrScopeCursorDecision(t *testing.T, stderr, wantDecision string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("stderr line not JSON %q: %v", line, err)
		}
		if entry["service_name"] == collector.ServiceName && entry["event"] == "scope_cursor" && entry["cursor_decision"] == wantDecision {
			return
		}
	}
	t.Fatalf("stderr missing canonical scope_cursor decision %q: %s", wantDecision, stderr)
}

// TestRunClaimSecretBearingStdinNeverLeaks proves malformed stdin carrying
// secrets in protocol, kind, unknown fields, or syntax errors never echoes
// them to stderr or the returned error string.
func TestRunClaimSecretBearingStdinNeverLeaks(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	cases := map[string]struct {
		input      string
		wantReason string
	}{
		"syntax":         {`{"protocol_version":"` + canarySecret + `",}`, collector.ReasonInvalidJSON},
		"protocol":       {`{"protocol_version":"` + canarySecret + `","claim":{"component_id":"x","instance_id":"x","collector_kind":"grafana","source_system":"grafana","scope":{"id":"grafana:prod","kind":"grafana_instance"},"generation_id":"g1"}}`, collector.ReasonUnsupportedProtocol},
		"collector_kind": {`{"protocol_version":"collector-sdk/v1alpha1","claim":{"component_id":"x","instance_id":"x","collector_kind":"` + canarySecret + `","source_system":"grafana","scope":{"id":"grafana:prod","kind":"grafana_instance"},"generation_id":"g1"}}`, collector.ReasonInvalidClaim},
		"unknown_field":  {`{"protocol_version":"collector-sdk/v1alpha1","` + canarySecret + `":1,"claim":{}}`, collector.ReasonInvalidJSON},
		"oversize":       {`{"protocol_version":"collector-sdk/v1alpha1","pad":"` + canarySecret + strings.Repeat("x", 1<<20) + `"}`, collector.ReasonOversizeRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runClaimWithDeps(context.Background(), nil,
				strings.NewReader(tc.input), &stdout, &stderr, testGetenv, fixedNow,
				telemetryDeps{disableGlobalProviders: true})
			if err == nil {
				t.Fatal("want decode failure")
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want empty", stdout.String())
			}
			assertNoCanary(t, stderr.String(), err.Error())
			assertStderrEventReason(t, stderr.String(), "collector.decode_request_failed", tc.wantReason)
		})
	}
}

// TestRunClaimTelemetryExportsAfterContextCancel proves CollectTelemetry and
// Shutdown use context.WithoutCancel: canceling after Handle still yields
// live Result.Telemetry.
func TestRunClaimTelemetryExportsAfterContextCancel(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	server := stubGrafana(t)
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer
	err := runClaimWithDeps(ctx, nil,
		bytes.NewReader(telemetryRequest(t, server.URL, &sdk.TraceContext{Traceparent: telemetryTraceparent})),
		&stdout, &stderr, testGetenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true, afterHandle: cancel})
	if err != nil {
		t.Fatalf("runClaimWithDeps() error = %v; stderr=%s", err, stderr.String())
	}
	wire := decodeStdoutWire(t, &stdout)
	assertLiveTelemetry(t, wire.Result)
}

// TestRunClaimDropsTelemetryOverCap proves telemetry is dropped (not facts)
// when the marshaled result would exceed MaxResultBytes after attaching it.
func TestRunClaimDropsTelemetryOverCap(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	server := stubGrafana(t)
	// First measure the no-telemetry size by using a tiny cap that keeps
	// facts but drops telemetry: cap=1 forces drop, result still written.
	var stdout, stderr bytes.Buffer
	err := runClaimWithDeps(context.Background(), nil,
		bytes.NewReader(telemetryRequest(t, server.URL, nil)),
		&stdout, &stderr, testGetenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true, maxResultBytes: 1})
	if err != nil {
		t.Fatalf("runClaimWithDeps() error = %v; stderr=%s", err, stderr.String())
	}
	wire := decodeStdoutWire(t, bytes.NewBuffer(append([]byte(nil), stdout.Bytes()...)))
	if wire.Telemetry != nil {
		t.Fatal("Telemetry should be dropped over cap")
	}
	if len(wire.Facts) == 0 {
		t.Fatal("facts must survive telemetry drop")
	}
	if !strings.Contains(stderr.String(), "collector.telemetry_dropped_over_cap") {
		t.Fatalf("stderr missing telemetry_dropped_over_cap WARN: %s", stderr.String())
	}
	// A generous cap keeps telemetry.
	var stdout2, stderr2 bytes.Buffer
	err = runClaimWithDeps(context.Background(), nil,
		bytes.NewReader(telemetryRequest(t, server.URL, nil)),
		&stdout2, &stderr2, testGetenv, fixedNow,
		telemetryDeps{disableGlobalProviders: true, maxResultBytes: collector.MaxResultBytes})
	if err != nil {
		t.Fatalf("generous cap error = %v; stderr=%s", err, stderr2.String())
	}
	wire2 := decodeStdoutWire(t, &stdout2)
	assertLiveTelemetry(t, wire2.Result)
	if collector.MaxResultBytes != 4<<20 {
		t.Fatalf("MaxResultBytes = %d, want 4<<20", collector.MaxResultBytes)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	if len(p) <= 1 {
		return 0, nil
	}
	return len(p) - 1, nil
}

// TestBootstrapErrorReasonPerEvent proves seed, decode, write, and marshal
// failures each emit their dedicated closed-set reason code per event_name.
func TestBootstrapErrorReasonPerEvent(t *testing.T) {
	t.Setenv("TRACEPARENT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	t.Run("seed_failed", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if err := run(context.Background(), []string{"seed"}, nil, &stdout, &stderr, testGetenv); err == nil {
			t.Fatal("run(seed) = nil, want error")
		}
		assertStderrEventReason(t, stderr.String(), "collector.seed_failed", collector.ReasonSeedFailed)
	})
	t.Run("bad_flag", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if err := runClaimWithDeps(context.Background(), []string{"--bogus"}, strings.NewReader("{}"), &stdout, &stderr, testGetenv, fixedNow, telemetryDeps{disableGlobalProviders: true}); err == nil {
			t.Fatal("runClaimWithDeps(--bogus) = nil, want error")
		}
		assertStderrEventReason(t, stderr.String(), "collector.decode_request_failed", collector.ReasonInvalidClaim)
	})
	t.Run("unexpected_arg", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if err := runClaimWithDeps(context.Background(), []string{"extra"}, strings.NewReader("{}"), &stdout, &stderr, testGetenv, fixedNow, telemetryDeps{disableGlobalProviders: true}); err == nil {
			t.Fatal("runClaimWithDeps(extra) = nil, want error")
		}
		assertStderrEventReason(t, stderr.String(), "collector.decode_request_failed", collector.ReasonInvalidClaim)
	})
	t.Run("stdout_write_error", func(t *testing.T) {
		server := stubGrafana(t)
		var stderr bytes.Buffer
		err := runClaimWithDeps(context.Background(), nil, bytes.NewReader(telemetryRequest(t, server.URL, nil)), errWriter{}, &stderr, testGetenv, fixedNow, telemetryDeps{disableGlobalProviders: true})
		if err == nil {
			t.Fatal("runClaimWithDeps(errWriter) = nil, want error")
		}
		assertStderrEventReason(t, stderr.String(), "collector.write_result_failed", collector.ReasonWriteResultFailed)
	})
	t.Run("stdout_short_write", func(t *testing.T) {
		server := stubGrafana(t)
		var stderr bytes.Buffer
		err := runClaimWithDeps(context.Background(), nil, bytes.NewReader(telemetryRequest(t, server.URL, nil)), shortWriter{}, &stderr, testGetenv, fixedNow, telemetryDeps{disableGlobalProviders: true})
		if !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("runClaimWithDeps(shortWriter) error = %v, want io.ErrShortWrite", err)
		}
		assertStderrEventReason(t, stderr.String(), "collector.write_result_failed", collector.ReasonWriteResultFailed)
	})
	t.Run("marshal_write_failure", func(t *testing.T) {
		var stderr bytes.Buffer
		logWriteFailure(context.Background(), &stderr, testGetenv, nil, context.Background())
		assertStderrEventReason(t, stderr.String(), "collector.write_result_failed", collector.ReasonWriteResultFailed)
	})
}
