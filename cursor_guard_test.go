// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

func TestGuardAndAgeCapForceFullEmit(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	type tc struct {
		name       string
		config     func() map[string]any
		now        time.Time
		wantReason string
		want       scopecursor.Decision
	}
	cases := []tc{
		{
			name: "config fingerprint mismatch",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) {
					c["metadata"].(map[string]any)[scopecursor.MetaConfigFingerprint] = strings.Repeat("0", 64)
				})
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionMiss, wantReason: "guard_mismatch",
		},
		{
			name: "digest version mismatch",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) {
					c["metadata"].(map[string]any)[scopecursor.MetaDigestVersion] = "grafana-cursor-v0"
				})
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionMiss, wantReason: "guard_mismatch",
		},
		{
			name: "metadata absent",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) { delete(c, "metadata") })
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionMiss, wantReason: "guard_mismatch",
		},
		{
			name:   "age cap exactly 24h",
			config: func() map[string]any { return hostCursorConfig(first.update, nil) },
			now:    cursorNow.Add(24 * time.Hour), want: scopecursor.DecisionBackstopForced, wantReason: "age_cap",
		},
		{
			name:   "age cap exceeded",
			config: func() map[string]any { return hostCursorConfig(first.update, nil) },
			now:    cursorNow.Add(48 * time.Hour), want: scopecursor.DecisionBackstopForced, wantReason: "age_cap",
		},
		{
			name: "full_at missing",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) {
					delete(c["metadata"].(map[string]any), scopecursor.MetaFullAt)
				})
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionBackstopForced, wantReason: "age_cap",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := runCursor(t, stubSnapshot(), c.config(), c.now, nil)
			run.wantDecision(t, c.want, c.wantReason)
			if run.result.State != sdk.ResultComplete || len(run.result.Facts) == 0 {
				t.Fatalf("state=%q facts=%d, want a full complete emit", run.result.State, len(run.result.Facts))
			}
			if run.update == nil || run.update.Hold || run.update.CursorValue != run.result.Generation.FreshnessHint {
				t.Fatalf("cursor = %+v, want a fresh advance", run.update)
			}
			if run.update.Metadata[scopecursor.MetaFullAt] != c.now.Format(time.RFC3339) {
				t.Fatalf("full_at = %q, want reset to now %q", run.update.Metadata[scopecursor.MetaFullAt], c.now.Format(time.RFC3339))
			}
		})
	}
}

// TestConfigChangeInvalidatesCursor changes the effective target config (not
// the cursor) and proves the stored fingerprint no longer matches.
func TestConfigChangeInvalidatesCursor(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	config := hostCursorConfig(first.update, nil)
	config["targets"].([]any)[0].(map[string]any)["resource_limit"] = 7
	run := runCursor(t, stubSnapshot(), config, cursorNow.Add(time.Hour), nil)
	run.wantDecision(t, scopecursor.DecisionMiss, "guard_mismatch")
	if run.result.State != sdk.ResultComplete || len(run.result.Facts) == 0 {
		t.Fatalf("state=%q facts=%d, want a full emit after a config change", run.result.State, len(run.result.Facts))
	}
}

func TestTokenRotationDoesNotInvalidateCursor(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	handler := Handler{
		Getenv: func(key string) string {
			if key == "GRAFANA_TOKEN" {
				return "rotated-token"
			}
			return testEnv(key)
		},
		Now: func() time.Time { return cursorNow.Add(time.Hour) },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return stubEvidenceClient{result: stubSnapshot()}, nil
		},
	}
	result, _ := handler.HandleWithCursor(context.Background(), Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          hostCursorConfig(first.update, nil),
	})
	if result.State != sdk.ResultUnchanged {
		t.Fatalf("state = %q, want unchanged after a token rotation", result.State)
	}
}

func TestDegradedCollectionHoldsCursor(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	cases := map[string]struct {
		mutate    func(*grafana.CollectionResult)
		wantState sdk.ResultState
	}{
		"partial": {
			mutate:    func(s *grafana.CollectionResult) { s.Stats.Partial = true },
			wantState: sdk.ResultPartial,
		},
		"truncated": {
			mutate:    func(s *grafana.CollectionResult) { s.Stats.Truncated = true },
			wantState: sdk.ResultPartial,
		},
		"warning on a complete result": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "dashboard", ResourceID: "dashboard-uid-9", Reason: grafana.WarningPermissionHidden}}
			},
			wantState: sdk.ResultComplete,
		},
	}
	for name, c := range cases {
		for _, withCursor := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				snap := stubSnapshot()
				c.mutate(&snap)
				config := testConfig()
				if withCursor {
					config = hostCursorConfig(first.update, nil)
				}
				run := runCursor(t, snap, config, cursorNow.Add(time.Hour), nil)
				if run.result.State != c.wantState {
					t.Fatalf("state = %q, want %q", run.result.State, c.wantState)
				}
				if len(run.result.Facts) == 0 {
					t.Fatal("a degraded result must still emit its facts")
				}
				if _, err := sdk.NewValidator(Contract()).ValidateResult(run.result); err != nil {
					t.Fatalf("ValidateResult(degraded) error = %v, want nil", err)
				}
				if run.update == nil || !run.update.Hold || run.update.CursorValue != "" || len(run.update.Metadata) != 0 {
					t.Fatalf("cursor = %+v, want exactly hold=true", run.update)
				}
				run.wantDecision(t, scopecursor.DecisionHeld, "")
				var top map[string]json.RawMessage
				if err := json.Unmarshal(run.wire, &top); err != nil {
					t.Fatalf("decode wire: %v", err)
				}
				if string(top["cursor"]) != `{"hold":true}` {
					t.Fatalf(`wire cursor = %s, want {"hold":true}`, top["cursor"])
				}
			})
		}
	}
}

func TestRetryableAndTerminalNeverEmitCursor(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	config := hostCursorConfig(first.update, nil)
	cases := map[string]struct {
		client    grafana.EvidenceClient
		config    map[string]any
		wantState sdk.ResultState
	}{
		"provider failure retryable": {
			client:    stubEvidenceClient{err: errors.New("boom")},
			config:    config,
			wantState: sdk.ResultRetryable,
		},
		"scope not configured retryable": {
			client: stubEvidenceClient{result: stubSnapshot()},
			config: func() map[string]any {
				c := hostCursorConfig(first.update, nil)
				c["targets"].([]any)[0].(map[string]any)["scope_id"] = "grafana:other"
				return c
			}(),
			wantState: sdk.ResultRetryable,
		},
		"invalid config terminal": {
			client: stubEvidenceClient{result: stubSnapshot()},
			config: func() map[string]any {
				c := hostCursorConfig(first.update, nil)
				c["bogus_key"] = true
				return c
			}(),
			wantState: sdk.ResultTerminal,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := runCursor(t, stubSnapshot(), c.config, cursorNow.Add(time.Hour), c.client)
			if run.result.State != c.wantState {
				t.Fatalf("state = %q, want %q", run.result.State, c.wantState)
			}
			if run.update != nil {
				t.Fatalf("cursor = %+v, want none on %s", run.update, c.wantState)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(run.wire, &top); err != nil {
				t.Fatalf("decode wire: %v", err)
			}
			if _, present := top["cursor"]; present {
				t.Fatal(`wire result carries a "cursor" on a retryable/terminal result`)
			}
		})
	}
}

// TestMalformedHostCursorFallsBackToFullEmit proves a malformed injected
// cursor is ignored (one ignored_invalid line) and the claim stays a full,
// non-terminal collection that re-arms the cursor.
func TestMalformedHostCursorFallsBackToFullEmit(t *testing.T) {
	t.Parallel()

	for _, value := range []any{
		"just-a-string",
		map[string]any{"bogus": true},
		map[string]any{"cursor_value": strings.Repeat("x", 64<<10)},
		map[string]any{"updated_at": "not-a-time"},
	} {
		config := testConfig()
		config["host_scope_cursor"] = value
		run := runCursor(t, stubSnapshot(), config, cursorNow, nil)
		run.wantDecision(t, scopecursor.DecisionIgnoredInvalid, run.decisions[0]["reason"])
		if run.decisions[0]["reason"] == "" {
			t.Fatalf("decision = %v, want a closed invalid reason", run.decisions[0])
		}
		if run.result.State != sdk.ResultComplete || len(run.result.Facts) == 0 {
			t.Fatalf("state=%q facts=%d, want a full complete emit", run.result.State, len(run.result.Facts))
		}
		if run.update == nil || run.update.Hold || run.update.CursorValue == "" {
			t.Fatalf("cursor = %+v, want a re-armed advance", run.update)
		}
	}
}

func TestHandleDiscardsCursorAndMatchesHandleWithCursorResult(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())
	config := hostCursorConfig(first.update, nil)
	later := cursorNow.Add(time.Hour)
	handler := Handler{
		Getenv: testEnv,
		Now:    func() time.Time { return later },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return stubEvidenceClient{result: stubSnapshot()}, nil
		},
	}
	request := Request{ProtocolVersion: sdk.ProtocolVersionV1Alpha1, Claim: testClaim(), Contract: Contract(), Config: config}
	viaHandle, err := json.Marshal(handler.Handle(context.Background(), request))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := handler.HandleWithCursor(context.Background(), request)
	viaCursor, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(viaHandle, viaCursor) {
		t.Fatalf("Handle and HandleWithCursor disagree:\n%s\n%s", viaHandle, viaCursor)
	}
}

// TestDegradedDetectsPartialAndWarningStatuses covers the status-based
// degraded signal independently of coverage_warning facts.
func TestDegradedDetectsPartialAndWarningStatuses(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		result sdk.Result
		want   bool
	}{
		"clean":           {result: sdk.Result{State: sdk.ResultComplete}, want: false},
		"progress status": {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusProgress}}}, want: false},
		"partial status":  {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusProgress, Partial: true}}}, want: true},
		"warning count":   {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusProgress, WarningCount: 2}}}, want: true},
		"warning class":   {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusWarning}}}, want: true},
		"warning fact":    {result: sdk.Result{Facts: []sdk.Fact{{Kind: grafana.KindCoverageWarning}}}, want: true},
	}
	for name, tc := range cases {
		if got := degraded(tc.result); got != tc.want {
			t.Errorf("%s: degraded() = %v, want %v", name, got, tc.want)
		}
	}
}

// TestEmptyDigestHoldsCursor proves a complete result without a freshness
// digest can never advance or short-circuit a cursor.
func TestEmptyDigestHoldsCursor(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	handler := Handler{Stderr: &stderr}
	result, update := handler.finishCursor(sdk.Result{State: sdk.ResultComplete}, hostCursor{}, "fingerprint")
	if result.State != sdk.ResultComplete || update == nil || !update.Hold {
		t.Fatalf("state=%q update=%+v, want complete with hold", result.State, update)
	}
	result, update = handler.finishCursor(sdk.Result{State: sdk.ResultTerminal}, hostCursor{}, "fingerprint")
	if update != nil || result.State != sdk.ResultTerminal {
		t.Fatalf("terminal state=%q update=%+v, want no cursor", result.State, update)
	}
}
