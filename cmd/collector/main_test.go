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
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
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
		var wire scopecursor.WireResult
		decoder := json.NewDecoder(&stdout)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&wire); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		result := wire.Result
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

// runWire runs one claim through the command with an optional injected
// host_scope_cursor and decodes the exact stdout wire result.
func runWire(t *testing.T, serverURL string, cursor any, now time.Time) (scopecursor.WireResult, string) {
	t.Helper()
	var request map[string]any
	if err := json.Unmarshal(smokeRequest(t, serverURL, smokeGrant()), &request); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if cursor != nil {
		request["config"].(map[string]any)["host_scope_cursor"] = cursor
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if err := runClaim(context.Background(), nil, bytes.NewReader(raw), &stdout, &stderr, testGetenv, func() time.Time { return now }); err != nil {
		t.Fatalf("runClaim() error = %v, stderr = %s", err, stderr.String())
	}
	var wire scopecursor.WireResult
	decoder := json.NewDecoder(&stdout)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		t.Fatalf("decode wire result: %v", err)
	}
	return wire, stderr.String()
}

// TestRunClaimAdvancesThenReportsUnchangedThroughTheWire is the end-to-end
// Release E proof against a real HTTP client: claim one advances the cursor,
// feeding that exact cursor back makes claim two an unchanged result with zero
// facts and the cursor preserved, and the stored full_at is not advanced.
func TestRunClaimAdvancesThenReportsUnchangedThroughTheWire(t *testing.T) {
	t.Parallel()

	server := stubGrafana(t)
	first, _ := runWire(t, server.URL, nil, fixedNow())
	if first.State != sdk.ResultComplete || first.Cursor == nil || first.Cursor.Hold || first.Cursor.CursorValue == "" {
		t.Fatalf("first state=%q cursor=%+v, want complete with an advance", first.State, first.Cursor)
	}
	if first.Cursor.CursorValue != first.Generation.FreshnessHint {
		t.Fatalf("cursor_value = %q, want the freshness hint %q", first.Cursor.CursorValue, first.Generation.FreshnessHint)
	}
	metadata := map[string]any{}
	for k, v := range first.Cursor.Metadata {
		metadata[k] = v
	}
	hostCursor := map[string]any{
		"cursor_value": first.Cursor.CursorValue,
		"metadata":     metadata,
		"cas_version":  1,
		"updated_at":   fixedNow().Format(time.RFC3339),
	}

	second, stderr := runWire(t, server.URL, hostCursor, fixedNow().Add(3*time.Hour))
	if second.State != sdk.ResultUnchanged || len(second.Facts) != 0 {
		t.Fatalf("second state=%q facts=%d, want unchanged with zero facts", second.State, len(second.Facts))
	}
	if second.Cursor == nil || second.Cursor.CursorValue != first.Cursor.CursorValue ||
		second.Cursor.Metadata[scopecursor.MetaFullAt] != fixedNow().Format(time.RFC3339) {
		t.Fatalf("second cursor = %+v, want preserved value and original full_at", second.Cursor)
	}
	if !strings.Contains(stderr, `"cursor_decision":"unchanged"`) {
		t.Fatalf("stderr = %q, want an unchanged diagnostic", stderr)
	}

	// Past the 24h age cap the same content must emit in full again.
	third, stderr := runWire(t, server.URL, hostCursor, fixedNow().Add(25*time.Hour))
	if third.State != sdk.ResultComplete || len(third.Facts) == 0 {
		t.Fatalf("third state=%q facts=%d, want a full backstop emit", third.State, len(third.Facts))
	}
	if !strings.Contains(stderr, `"cursor_decision":"backstop_forced"`) {
		t.Fatalf("stderr = %q, want a backstop_forced diagnostic", stderr)
	}
}

// TestRunClaimToleratesMalformedHostCursor keeps the fail-open contract: any
// unusable cursor yields a full non-terminal collection that re-arms the cursor.
func TestRunClaimToleratesMalformedHostCursor(t *testing.T) {
	t.Parallel()

	server := stubGrafana(t)
	for name, cursor := range map[string]any{
		"malformed": "not-an-object",
		"oversized": map[string]any{"cursor_value": strings.Repeat("x", 64<<10)},
	} {
		wire, stderr := runWire(t, server.URL, cursor, fixedNow())
		if wire.State == sdk.ResultTerminal || len(wire.Facts) == 0 {
			t.Fatalf("%s: state=%q facts=%d, want a full collected result", name, wire.State, len(wire.Facts))
		}
		if wire.Cursor == nil || wire.Cursor.CursorValue == "" {
			t.Fatalf("%s: cursor = %+v, want a re-armed advance", name, wire.Cursor)
		}
		if !strings.Contains(stderr, `"cursor_decision":"ignored_invalid"`) || strings.Contains(stderr, "xxxx") {
			t.Fatalf("%s: stderr = %q, want one bounded ignored_invalid line", name, stderr)
		}
	}
}

// TestRunClaimStaleAfterUnchangedAndDegradedRecoveryThroughTheWire proves
// end-to-end through the real HTTPClient and stdio wire that:
//  1. A complete scan with stale_after emitting WarningStale advances on claim 1
//     and short-circuits to ResultUnchanged on claim 2.
//  2. A degraded partial scan (dashboard detail 403) advances the cursor to
//     grafana-unconfirmed so claim 4 (clean recovery) emits in full rather than
//     stranding the graph on degraded evidence.
func TestRunClaimStaleAfterUnchangedAndDegradedRecoveryThroughTheWire(t *testing.T) {
	t.Parallel()

	degraded := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`[{"id":1,"uid":"dash-1","title":"Smoke","type":"dash-db","url":"/d/dash-1"}]`))
		case "/api/dashboards/uid/dash-1":
			if degraded {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"forbidden"}`))
				return
			}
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
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	runWithStaleAfter := func(cursor any, now time.Time) (scopecursor.WireResult, string) {
		var request map[string]any
		if err := json.Unmarshal(smokeRequest(t, server.URL, smokeGrant()), &request); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		cfg := request["config"].(map[string]any)
		cfg["targets"].([]any)[0].(map[string]any)["stale_after"] = "24h"
		if cursor != nil {
			cfg["host_scope_cursor"] = cursor
		}
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		var stdout, stderr bytes.Buffer
		if err := runClaim(context.Background(), nil, bytes.NewReader(raw), &stdout, &stderr, testGetenv, func() time.Time { return now }); err != nil {
			t.Fatalf("runClaim() error = %v, stderr = %s", err, stderr.String())
		}
		var wire scopecursor.WireResult
		decoder := json.NewDecoder(&stdout)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&wire); err != nil {
			t.Fatalf("decode wire result: %v", err)
		}
		return wire, stderr.String()
	}

	toHostCursor := func(u *scopecursor.Update, cas int, at time.Time) map[string]any {
		hc := map[string]any{
			"cursor_value": u.CursorValue,
			"cas_version":  cas,
			"updated_at":   at.Format(time.RFC3339),
		}
		if len(u.Metadata) > 0 {
			meta := map[string]any{}
			for k, v := range u.Metadata {
				meta[k] = v
			}
			hc["metadata"] = meta
		}
		return hc
	}

	// Claim 1: complete scan with stale_after emits WarningStale and advances cursor.
	first, _ := runWithStaleAfter(nil, fixedNow())
	if first.State != sdk.ResultComplete || first.Cursor == nil || first.Cursor.CursorValue != first.Generation.FreshnessHint {
		t.Fatalf("claim1 state=%q cursor=%+v, want complete digest advance", first.State, first.Cursor)
	}
	hasStaleWarning := false
	for _, f := range first.Facts {
		if f.Kind == "observability.coverage_warning" && f.Payload["warning_kind"] == "stale" {
			hasStaleWarning = true
		}
	}
	if !hasStaleWarning {
		t.Fatal("claim1 emitted no stale coverage_warning fact")
	}

	// Claim 2: identical stale state returns ResultUnchanged with zero facts.
	second, _ := runWithStaleAfter(toHostCursor(first.Cursor, 1, fixedNow()), fixedNow().Add(time.Hour))
	if second.State != sdk.ResultUnchanged || len(second.Facts) != 0 {
		t.Fatalf("claim2 state=%q facts=%d, want unchanged with zero facts", second.State, len(second.Facts))
	}

	// Claim 3: degraded partial scan emits grafana-unconfirmed sentinel.
	degraded = true
	third, stderr3 := runWithStaleAfter(toHostCursor(second.Cursor, 2, fixedNow().Add(time.Hour)), fixedNow().Add(2*time.Hour))
	if third.State != sdk.ResultPartial || len(third.Facts) == 0 {
		t.Fatalf("claim3 state=%q facts=%d, want partial with facts", third.State, len(third.Facts))
	}
	if third.Cursor == nil || third.Cursor.Hold || third.Cursor.CursorValue != collector.CursorUnconfirmedSentinel || len(third.Cursor.Metadata) != 0 {
		t.Fatalf("claim3 cursor = %+v, want grafana-unconfirmed sentinel", third.Cursor)
	}
	if !strings.Contains(stderr3, `"cursor_decision":"advanced"`) || !strings.Contains(stderr3, `"reason":"unconfirmed"`) {
		t.Fatalf("claim3 stderr = %q, want advanced/unconfirmed", stderr3)
	}

	// Claim 4: Grafana recovers to identical clean state; must emit full ResultComplete, not ResultUnchanged.
	degraded = false
	fourth, stderr4 := runWithStaleAfter(toHostCursor(third.Cursor, 3, fixedNow().Add(2*time.Hour)), fixedNow().Add(3*time.Hour))
	if fourth.State != sdk.ResultComplete || len(fourth.Facts) == 0 {
		t.Fatalf("claim4 state=%q facts=%d, want full complete recovery", fourth.State, len(fourth.Facts))
	}
	if !strings.Contains(stderr4, `"cursor_decision":"miss"`) || !strings.Contains(stderr4, `"reason":"unconfirmed"`) {
		t.Fatalf("claim4 stderr = %q, want miss/unconfirmed", stderr4)
	}
}
