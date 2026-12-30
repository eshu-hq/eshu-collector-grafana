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
	"github.com/eshu-hq/eshu-sdk/collector/scopecursor"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
)

var cursorNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

type cursorRun struct {
	result    sdk.Result
	update    *scopecursor.Update
	decisions []map[string]string
	wire      []byte
}

// runCursor drives one claim through HandleWithCursor and the production wire
// encoder, returning the result, the cursor update, and every stderr
// diagnostic record.
func runCursor(
	t *testing.T,
	snapshot grafana.CollectionResult,
	config map[string]any,
	now time.Time,
	client grafana.EvidenceClient,
) cursorRun {
	t.Helper()
	if client == nil {
		client = stubEvidenceClient{result: snapshot}
	}
	var stderr bytes.Buffer
	handler := Handler{
		Getenv: testEnv,
		Now:    func() time.Time { return now },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return client, nil
		},
		Logger: slog.New(slog.NewJSONHandler(&stderr, nil)),
	}
	result, update := handler.HandleWithCursor(context.Background(), Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          config,
		Grant:           testGrant(),
	})
	var wire bytes.Buffer
	if err := scopecursor.Encode(&wire, result, update); err != nil {
		t.Fatalf("scopecursor.Encode() error = %v, want nil", err)
	}
	run := cursorRun{result: result, update: update, wire: wire.Bytes()}
	for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		if line == "" {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("stderr line %q is not JSON: %v", line, err)
		}
		if raw["event"] != "scope_cursor" {
			continue
		}
		record := map[string]string{}
		for _, key := range []string{"event", "cursor_decision", "reason"} {
			if value, ok := raw[key].(string); ok {
				record[key] = value
			}
		}
		run.decisions = append(run.decisions, record)
	}
	return run
}

func (r cursorRun) wantDecision(t *testing.T, want scopecursor.Decision, wantReason string) {
	t.Helper()
	if len(r.decisions) != 1 {
		t.Fatalf("stderr decisions = %v, want exactly one", r.decisions)
	}
	got := r.decisions[0]
	if got["event"] != "scope_cursor" || got["cursor_decision"] != string(want) || got["reason"] != wantReason {
		t.Fatalf("stderr decision = %v, want %s/%q", got, want, wantReason)
	}
}

// hostCursorConfig turns an emitted cursor update into the host_scope_cursor
// config a later claim receives, as the host would store and inject it.
func hostCursorConfig(update *scopecursor.Update, mutate func(map[string]any)) map[string]any {
	cursor := map[string]any{
		"cursor_value": update.CursorValue,
		"cas_version":  float64(1),
		"updated_at":   cursorNow.Format(time.RFC3339),
	}
	meta := map[string]any{}
	for k, v := range update.Metadata {
		meta[k] = v
	}
	cursor["metadata"] = meta
	if mutate != nil {
		mutate(cursor)
	}
	config := testConfig()
	config["host_scope_cursor"] = cursor
	return config
}

func firstAdvance(t *testing.T, snapshot grafana.CollectionResult) cursorRun {
	t.Helper()
	run := runCursor(t, snapshot, testConfig(), cursorNow, nil)
	if run.result.State != sdk.ResultComplete || run.update == nil || run.update.Hold {
		t.Fatalf("first claim state=%q update=%+v, want complete with a cursor advance", run.result.State, run.update)
	}
	return run
}

func TestFirstClaimEmitsFullResultAndAdvancesCursor(t *testing.T) {
	t.Parallel()

	run := runCursor(t, stubSnapshot(), testConfig(), cursorNow, nil)
	run.wantDecision(t, scopecursor.DecisionMiss, "")
	if run.result.State != sdk.ResultComplete || len(run.result.Facts) == 0 {
		t.Fatalf("state=%q facts=%d, want a full complete result", run.result.State, len(run.result.Facts))
	}
	if _, err := sdk.NewValidator(Contract()).ValidateResult(run.result); err != nil {
		t.Fatalf("ValidateResult(complete) error = %v, want nil", err)
	}
	hint := run.result.Generation.FreshnessHint
	if !strings.HasPrefix(hint, "grafana_observed_metadata:") {
		t.Fatalf("freshness hint = %q, want the content digest", hint)
	}
	update := run.update
	if update == nil || update.CursorValue != hint || update.Hold {
		t.Fatalf("cursor = %+v, want cursor_value == freshness hint and no hold", update)
	}
	fp := update.Metadata[scopecursor.MetaConfigFingerprint]
	if len(fp) != 64 || update.Metadata[scopecursor.MetaDigestVersion] != "grafana-cursor-v1" {
		t.Fatalf("metadata = %v, want 64-hex config_fingerprint and digest_version grafana-cursor-v1", update.Metadata)
	}
	if update.Metadata[scopecursor.MetaFullAt] != cursorNow.Format(time.RFC3339) {
		t.Fatalf("full_at = %q, want %q", update.Metadata[scopecursor.MetaFullAt], cursorNow.Format(time.RFC3339))
	}
	if len(update.Metadata) != 3 || update.ETag != "" || update.Serial != "" || update.WatermarkAt != "" {
		t.Fatalf("cursor carries extra fields: %+v", update)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(run.wire, &top); err != nil {
		t.Fatalf("decode wire: %v", err)
	}
	cursorJSON, ok := top["cursor"]
	if !ok {
		t.Fatal(`wire result has no top-level "cursor" object`)
	}
	for _, secret := range []string{"test-token", "grafana.example.test", "http", "GRAFANA_TOKEN"} {
		if strings.Contains(string(cursorJSON), secret) {
			t.Fatalf("cursor JSON %s leaks %q", cursorJSON, secret)
		}
	}
}

func TestSecondClaimWithUnchangedContentEmitsUnchangedWithZeroFacts(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	later := cursorNow.Add(2 * time.Hour)
	config := hostCursorConfig(first.update, nil)

	second := runCursor(t, stubSnapshot(), config, later, nil)
	second.wantDecision(t, scopecursor.DecisionUnchanged, "")
	if second.result.State != sdk.ResultUnchanged || len(second.result.Facts) != 0 {
		t.Fatalf("state=%q facts=%d, want unchanged with zero facts", second.result.State, len(second.result.Facts))
	}
	if len(second.result.Statuses) != 1 ||
		second.result.Statuses[0].Class != sdk.StatusProgress ||
		second.result.Statuses[0].FactCount != 0 {
		t.Fatalf("statuses = %+v, want one progress status with fact_count 0", second.result.Statuses)
	}
	if second.result.Generation.FreshnessHint != first.result.Generation.FreshnessHint {
		t.Fatalf("freshness hint = %q, want %q", second.result.Generation.FreshnessHint, first.result.Generation.FreshnessHint)
	}
	if second.result.Claim.GenerationID != testClaim().GenerationID {
		t.Fatal("unchanged result did not echo the claim")
	}
	if second.update == nil || second.update.Hold || second.update.CursorValue != first.update.CursorValue {
		t.Fatalf("cursor = %+v, want the cursor preserved", second.update)
	}
	if got := second.update.Metadata[scopecursor.MetaFullAt]; got != cursorNow.Format(time.RFC3339) {
		t.Fatalf("full_at = %q, want the original %q preserved (not advanced by an unchanged claim)", got, cursorNow.Format(time.RFC3339))
	}
	if _, err := sdk.NewValidator(Contract()).ValidateResult(second.result); err != nil {
		t.Fatalf("ValidateResult(unchanged) error = %v, want nil", err)
	}
}

func TestContentChangeForcesFullEmit(t *testing.T) {
	t.Parallel()

	base := func() grafana.CollectionResult {
		snap := stubSnapshot()
		snap.ContactPoints = []grafana.ContactPoint{{UID: "cp-1", Name: "ops-slack", IntegrationType: "slack"}}
		return snap
	}
	first := firstAdvance(t, base())
	cases := map[string]func(*grafana.CollectionResult){
		"dashboard changed": func(s *grafana.CollectionResult) { s.Resources[0].Title = "Checkout overview v2" },
		"dashboard deleted": func(s *grafana.CollectionResult) { s.Resources = nil },
		"dashboard added": func(s *grafana.CollectionResult) {
			s.Resources = append(s.Resources, grafana.Resource{Class: grafana.ResourceClassDashboard, ID: 43, UID: "dashboard-uid-2", Title: "New"})
		},
		"rule changed":          func(s *grafana.CollectionResult) { s.Rules[0].Title = "Higher error rate" },
		"rule deleted":          func(s *grafana.CollectionResult) { s.Rules = nil },
		"contact point changed": func(s *grafana.CollectionResult) { s.ContactPoints[0].Name = "ops-pager" },
		"contact point deleted": func(s *grafana.CollectionResult) { s.ContactPoints = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			snap := base()
			mutate(&snap)
			run := runCursor(t, snap, hostCursorConfig(first.update, nil), cursorNow.Add(time.Hour), nil)
			run.wantDecision(t, scopecursor.DecisionAdvanced, "other")
			if run.result.State != sdk.ResultComplete || len(run.result.Facts) == 0 {
				t.Fatalf("state=%q facts=%d, want a full complete emit", run.result.State, len(run.result.Facts))
			}
			if run.update == nil || run.update.CursorValue != run.result.Generation.FreshnessHint ||
				run.update.CursorValue == first.update.CursorValue {
				t.Fatalf("cursor = %+v, want an advance to the new digest", run.update)
			}
		})
	}
}
