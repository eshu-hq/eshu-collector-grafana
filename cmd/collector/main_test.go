// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	collector "github.com/eshu-hq/eshu-collector-grafana"
	"github.com/eshu-hq/eshu-collector-grafana/grant"
)

// stubGrafana serves the three provider endpoints the entrypoint reads: one
// dashboard, one datasource, and one alert rule. It is the smallest provider
// surface that still yields source-instance, dashboard, and rule facts.
func stubGrafana(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`[{"id":1,"uid":"dash-1","title":"Smoke","type":"dash-db","url":"/d/dash-1"}]`))
		case "/api/dashboards/uid/dash-1":
			_, _ = w.Write([]byte(`{"meta":{"updated":"2026-05-16T11:00:00Z"},"dashboard":{"uid":"dash-1","title":"Smoke","panels":[]}}`))
		case "/api/datasources":
			_, _ = w.Write([]byte(`[{"id":1,"uid":"ds-1","name":"Prom","type":"prometheus","url":"http://prom:9090"}]`))
		case "/api/v1/provisioning/alert-rules":
			_, _ = w.Write([]byte(`[{"uid":"rule-1","title":"High errors","ruleGroup":"smoke","folderUID":"general","condition":"A","updated":"2026-05-16T11:00:00Z"}]`))
		case "/api/v1/provisioning/contact-points":
			_, _ = w.Write([]byte(`[{"uid":"cp-1","name":"default-slack","type":"slack","settings":{"recipient":"#ops"}}]`))
		case "/api/v1/provisioning/policies":
			_, _ = w.Write([]byte(`{"receiver":"default-slack"}`))
		case "/api/alertmanager/grafana/api/v2/alerts":
			_, _ = w.Write([]byte(`[{"fingerprint":"fp-1","status":{"state":"active"},"labels":{"alertname":"High errors","__alert_rule_uid__":"rule-1"}}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func smokeClaim() sdk.Claim {
	return sdk.Claim{
		ComponentID:   collector.ComponentID,
		InstanceID:    "collector-grafana",
		CollectorKind: collector.CollectorKind,
		SourceSystem:  collector.CollectorKind,
		Scope:         sdk.Scope{ID: "grafana:prod", Kind: "grafana_instance"},
		SourceRunID:   "smoke-run",
		GenerationID:  "grafana:smoke:1",
		WorkItemID:    "smoke-work",
		FencingToken:  "7",
		Attempt:       1,
		Deadline:      time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		ConfigHandle:  "smoke-config",
	}
}

func smokeConfig() map[string]any {
	return map[string]any{"targets": []any{map[string]any{
		"provider":    "grafana",
		"scope_id":    "grafana:prod",
		"instance_id": "prod",
		"base_url":    "https://grafana.example.test",
		"token_env":   "GRAFANA_TOKEN",
		"enabled":     true,
	}}}
}

func smokeGrant() grant.Grant {
	now := fixedNow()
	return grant.Grant{
		ProducerID: grant.ProducerID,
		Version:    grant.Version,
		Scope:      grant.Scope,
		Kinds: []grant.KindGrant{
			{Kind: "observability.source_instance", SchemaVersions: []string{"1.0.0"}},
			{Kind: "observability.observed_dashboard", SchemaVersions: []string{"1.0.0"}},
			{Kind: "observability.observed_rule", SchemaVersions: []string{"1.0.0"}},
			{Kind: "observability.contact_point", SchemaVersions: []string{"1.0.0"}},
			{Kind: "observability.active_alert", SchemaVersions: []string{"1.0.0"}},
			{Kind: "observability.coverage_warning", SchemaVersions: []string{"1.0.0"}},
		},
		IssuedAt:  now,
		ExpiresAt: now.Add(720 * time.Hour),
	}
}

func smokeRequest(t *testing.T, serverURL string, g grant.Grant) []byte {
	t.Helper()
	base := smokeConfig()
	for _, item := range base["targets"].([]any) {
		item.(map[string]any)["base_url"] = serverURL
	}
	request := collector.Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           smokeClaim(),
		Contract:        collector.Contract(),
		Config:          base,
		Grant:           g,
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("json.Marshal(request) error = %v", err)
	}
	return raw
}

func testGetenv(key string) string {
	switch key {
	case "GRAFANA_TOKEN":
		return "test-token"
	case collector.CollectorInstanceIDEnv:
		return "collector-grafana"
	}
	return ""
}

func fixedNow() time.Time {
	return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
}

// TestRunClaimServesOneRequestAsOneResult proves the stdin/stdout contract
// end to end through the command: one Request in, one Result out with facts,
// and the claim echoed back for the host identity check. Both arg shapes
// (bare and --sdk-stdio) behave the same.
func TestRunClaimServesOneRequestAsOneResult(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"--sdk-stdio"}} {
		server := stubGrafana(t)
		var stdout, stderr bytes.Buffer
		err := runClaim(context.Background(), args,
			bytes.NewReader(smokeRequest(t, server.URL, smokeGrant())),
			&stdout, &stderr, testGetenv, fixedNow)
		if err != nil {
			t.Fatalf("runClaim(%v) error = %v, stderr = %s", args, err, stderr.String())
		}
		var result sdk.Result
		decoder := json.NewDecoder(&stdout)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&result); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		if result.State != sdk.ResultComplete && result.State != sdk.ResultPartial {
			t.Fatalf("result state = %q, want complete or partial", result.State)
		}
		if result.ProtocolVersion != sdk.ProtocolVersionV1Alpha1 {
			t.Fatalf("protocol version = %q, want %q", result.ProtocolVersion, sdk.ProtocolVersionV1Alpha1)
		}
		if result.Claim.GenerationID != "grafana:smoke:1" {
			t.Fatalf("claim echo generation = %q, want the request claim", result.Claim.GenerationID)
		}
		byKind := map[string]int{}
		for _, fact := range result.Facts {
			byKind[fact.Kind]++
		}
		for _, kind := range []string{
			"observability.source_instance",
			"observability.observed_dashboard",
			"observability.observed_rule",
			"observability.contact_point",
			"observability.active_alert",
		} {
			if byKind[kind] == 0 {
				t.Fatalf("result facts = %v, want a %s fact", result.Facts, kind)
			}
		}
	}
}

// TestRunClaimProceedsWithoutDeliveredGrant pins the live-host contract at
// the binary edge: the host request carries no grant, so the run must
// collect (ops-qa grant_denied incident), not terminal-fail.
func TestRunClaimProceedsWithoutDeliveredGrant(t *testing.T) {
	t.Parallel()

	server := stubGrafana(t)
	var stdout, stderr bytes.Buffer
	err := runClaim(context.Background(), nil,
		bytes.NewReader(smokeRequest(t, server.URL, grant.Grant{})),
		&stdout, &stderr, testGetenv, fixedNow)
	if err != nil {
		t.Fatalf("runClaim() error = %v, want a result, not a process failure", err)
	}
	var result sdk.Result
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.State != sdk.ResultComplete && result.State != sdk.ResultPartial {
		t.Fatalf("result state = %q, want complete or partial without a delivered grant", result.State)
	}
	if len(result.Facts) == 0 {
		t.Fatal("result carries no facts, want evidence without a delivered grant")
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("stdout boom") }

// TestRunClaimSurfacesWriteErrors proves a stdout failure fails the command
// instead of silently dropping the result the host is waiting for.
func TestRunClaimSurfacesWriteErrors(t *testing.T) {
	t.Parallel()

	server := stubGrafana(t)
	err := runClaim(context.Background(), nil,
		bytes.NewReader(smokeRequest(t, server.URL, smokeGrant())),
		errWriter{}, &bytes.Buffer{}, testGetenv, fixedNow)
	if err == nil {
		t.Fatal("runClaim(write error) = nil, want an error")
	}
}

// TestRunRejectsUnexpectedArguments proves the run wrapper carries the claim
// runner's argument rejection to the process exit.
func TestRunRejectsUnexpectedArguments(t *testing.T) {
	t.Parallel()

	err := run(context.Background(), []string{"extra"},
		strings.NewReader("{}"), &bytes.Buffer{}, &bytes.Buffer{}, testGetenv)
	if err == nil {
		t.Fatal("run(extra arg) = nil, want an error")
	}
}

// TestRunClaimRejectsBadInput proves malformed host input fails the command
// before any provider contact: no partial result is written to stdout.
func TestRunClaimRejectsBadInput(t *testing.T) {
	t.Parallel()

	var stdout bytes.Buffer
	err := runClaim(context.Background(), nil,
		strings.NewReader("{}"), &stdout, &bytes.Buffer{}, testGetenv, fixedNow)
	if err == nil {
		t.Fatal("runClaim({}) = nil, want an error")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no partial result", stdout.String())
	}
}

// TestRunClaimRejectsUnexpectedArguments pins the CLI surface: the command
// serves one claim on stdio and takes no positional arguments.
func TestRunClaimRejectsUnexpectedArguments(t *testing.T) {
	t.Parallel()

	err := runClaim(context.Background(), []string{"extra"},
		strings.NewReader("{}"), &bytes.Buffer{}, &bytes.Buffer{}, testGetenv, fixedNow)
	if err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("runClaim(extra arg) error = %v, want the argument rejection", err)
	}
}

// TestRunClaimToleratesHostScopeCursorWithByteIdenticalStdout is the Release T
// binary-edge golden diff: a valid, malformed, or oversized host_scope_cursor
// in Request.Config never fails the command, and stdout is byte-identical to
// the same request without it, with no top-level "cursor" field.
func TestRunClaimToleratesHostScopeCursorWithByteIdenticalStdout(t *testing.T) {
	t.Parallel()

	server := stubGrafana(t)
	run := func(t *testing.T, cursor any, withCursor bool) []byte {
		t.Helper()
		base := smokeRequest(t, server.URL, smokeGrant())
		if withCursor {
			var request map[string]any
			if err := json.Unmarshal(base, &request); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			request["config"].(map[string]any)["host_scope_cursor"] = cursor
			var err error
			if base, err = json.Marshal(request); err != nil {
				t.Fatalf("encode request: %v", err)
			}
		}
		var stdout, stderr bytes.Buffer
		if err := runClaim(context.Background(), nil, bytes.NewReader(base), &stdout, &stderr, testGetenv, fixedNow); err != nil {
			t.Fatalf("runClaim() error = %v, stderr = %s", err, stderr.String())
		}
		return stdout.Bytes()
	}
	baseline := run(t, nil, false)
	var decoded sdk.Result
	if err := json.Unmarshal(baseline, &decoded); err != nil {
		t.Fatalf("decode baseline: %v", err)
	}
	if decoded.State == sdk.ResultTerminal || len(decoded.Facts) == 0 {
		t.Fatalf("baseline state = %q facts = %d, want a collected result", decoded.State, len(decoded.Facts))
	}
	cases := map[string]any{
		"valid": map[string]any{
			"cursor_value": "opaque", "etag": "e1", "serial": "7",
			"watermark_at": "2026-11-01T11:00:00Z",
			"metadata":     map[string]any{"config_fingerprint": "abc"},
			"cas_version":  3, "updated_at": "2026-11-01T11:30:00Z",
		},
		"malformed": "not-an-object",
		"oversized": map[string]any{"cursor_value": strings.Repeat("x", 64<<10)},
	}
	for name, cursor := range cases {
		got := run(t, cursor, true)
		if !bytes.Equal(got, baseline) {
			t.Fatalf("%s: stdout differs from the no-cursor baseline", name)
		}
		if bytes.Contains(got, []byte(`"cursor"`)) {
			t.Fatalf(`%s: stdout carries a "cursor" field, want none`, name)
		}
	}
}
