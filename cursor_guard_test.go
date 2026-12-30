// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/scopecursor"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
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
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionMiss, wantReason: "other",
		},
		{
			name: "digest version mismatch",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) {
					c["metadata"].(map[string]any)[scopecursor.MetaDigestVersion] = "grafana-cursor-v0"
				})
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionMiss, wantReason: "other",
		},
		{
			name: "metadata absent",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) { delete(c, "metadata") })
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionMiss, wantReason: "other",
		},
		{
			name:   "age cap exactly 24h",
			config: func() map[string]any { return hostCursorConfig(first.update, nil) },
			now:    cursorNow.Add(24 * time.Hour), want: scopecursor.DecisionBackstopForced, wantReason: "other",
		},
		{
			name:   "age cap exceeded",
			config: func() map[string]any { return hostCursorConfig(first.update, nil) },
			now:    cursorNow.Add(48 * time.Hour), want: scopecursor.DecisionBackstopForced, wantReason: "other",
		},
		{
			name: "full_at missing",
			config: func() map[string]any {
				return hostCursorConfig(first.update, func(c map[string]any) {
					delete(c["metadata"].(map[string]any), scopecursor.MetaFullAt)
				})
			},
			now: cursorNow.Add(time.Hour), want: scopecursor.DecisionBackstopForced, wantReason: "other",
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
	run.wantDecision(t, scopecursor.DecisionMiss, "other")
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

func TestDegradedCollectionAdvancesToUnconfirmedSentinel(t *testing.T) {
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
		"permission_hidden on complete": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "dashboard", ResourceID: "dashboard-uid-9", Reason: grafana.WarningPermissionHidden}}
			},
			wantState: sdk.ResultComplete,
		},
		"rate_limited on complete": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "alert_rule", Reason: grafana.WarningRateLimited}}
			},
			wantState: sdk.ResultComplete,
		},
		"unsupported on complete": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "contact_point", Reason: grafana.WarningUnsupported}}
			},
			wantState: sdk.ResultComplete,
		},
		"partial warning on complete": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "dashboard", Reason: grafana.WarningPartial}}
			},
			wantState: sdk.ResultComplete,
		},
		"truncated warning on complete": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "dashboard", Reason: grafana.WarningTruncated}}
			},
			wantState: sdk.ResultComplete,
		},
		"unknown warning on complete": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: "dashboard", Reason: "unrecognized_future_warning"}}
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
				if run.result.Generation.FreshnessHint == first.result.Generation.FreshnessHint {
					t.Fatalf("degraded freshness_hint %q copied prior clean digest", run.result.Generation.FreshnessHint)
				}
				if _, err := sdk.NewValidator(Contract()).ValidateResult(run.result); err != nil {
					t.Fatalf("ValidateResult(degraded) error = %v, want nil", err)
				}
				if run.update == nil || run.update.Hold || run.update.CursorValue != CursorUnconfirmedSentinel ||
					run.update.ETag != "" || run.update.Serial != "" || run.update.WatermarkAt != "" || len(run.update.Metadata) != 0 {
					t.Fatalf("cursor = %+v, want exact unconfirmed sentinel advance", run.update)
				}
				run.wantDecision(t, scopecursor.DecisionAdvanced, "other")
				var top map[string]json.RawMessage
				if err := json.Unmarshal(run.wire, &top); err != nil {
					t.Fatalf("decode wire: %v", err)
				}
				if string(top["cursor"]) != `{"cursor_value":"grafana-unconfirmed"}` {
					t.Fatalf(`wire cursor = %s, want {"cursor_value":"grafana-unconfirmed"}`, top["cursor"])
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
		client            grafana.EvidenceClient
		config            map[string]any
		wantState         sdk.ResultState
		wantInvalidReason string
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
		"provider failure with malformed cursor logs ignored_invalid only": {
			client: stubEvidenceClient{err: errors.New("boom")},
			config: func() map[string]any {
				c := testConfig()
				c["host_scope_cursor"] = "not-an-object"
				return c
			}(),
			wantState:         sdk.ResultRetryable,
			wantInvalidReason: scopecursor.InvalidReasonNotObject,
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
			if c.wantInvalidReason == "" {
				if len(run.decisions) != 0 {
					t.Fatalf("stderr decisions = %v, want none on %s with valid cursor", run.decisions, c.wantState)
				}
			} else {
				run.wantDecision(t, scopecursor.DecisionIgnoredInvalid, c.wantInvalidReason)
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

// TestDegradedDetectsPartialAndWarningStatuses covers status and warning-kind
// degradation classification, allowing strictly informational warnings
// (stale, manual_provider_resource) when accounted for without partial/failure.
func TestDegradedDetectsPartialAndWarningStatuses(t *testing.T) {
	t.Parallel()

	warningFact := func(kind any) sdk.Fact {
		if kind == nil {
			return sdk.Fact{Kind: grafana.KindCoverageWarning}
		}
		return sdk.Fact{
			Kind:    grafana.KindCoverageWarning,
			Payload: map[string]any{"warning_kind": kind},
		}
	}
	cases := map[string]struct {
		result sdk.Result
		want   bool
	}{
		"clean":                  {result: sdk.Result{State: sdk.ResultComplete}, want: false},
		"progress status":        {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusProgress}}}, want: false},
		"stale only":             {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale)}}, want: false},
		"manual resource only":   {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningManualProviderResource)}}, want: false},
		"info with matching cnt": {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale), warningFact(grafana.WarningManualProviderResource)}, Statuses: []sdk.Status{{Class: sdk.StatusProgress, WarningCount: 2}}}, want: false},
		"info with warn status":  {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale)}, Statuses: []sdk.Status{{Class: sdk.StatusWarning, WarningCount: 1}}}, want: false},
		"partial status":         {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale)}, Statuses: []sdk.Status{{Class: sdk.StatusProgress, Partial: true, WarningCount: 1}}}, want: true},
		"failure status":         {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale)}, Statuses: []sdk.Status{{Class: sdk.StatusFailure}}}, want: true},
		"negative warning count": {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusProgress, WarningCount: -1}}}, want: true},
		"unrepresented count":    {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusProgress, WarningCount: 2}}}, want: true},
		"count exceeds facts":    {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale)}, Statuses: []sdk.Status{{Class: sdk.StatusProgress, WarningCount: 2}}}, want: true},
		"count below facts":      {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale), warningFact(grafana.WarningStale)}, Statuses: []sdk.Status{{Class: sdk.StatusProgress, WarningCount: 1}}}, want: true},
		"warning status no fact": {result: sdk.Result{Statuses: []sdk.Status{{Class: sdk.StatusWarning}}}, want: true},
		"warning status cnt 0":   {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale)}, Statuses: []sdk.Status{{Class: sdk.StatusWarning, WarningCount: 0}}}, want: true},
		"missing warning_kind":   {result: sdk.Result{Facts: []sdk.Fact{warningFact(nil)}}, want: true},
		"non-string kind":        {result: sdk.Result{Facts: []sdk.Fact{warningFact(42)}}, want: true},
		"unknown warning_kind":   {result: sdk.Result{Facts: []sdk.Fact{warningFact("future_kind")}}, want: true},
		"rate_limited fact":      {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningRateLimited)}}, want: true},
		"truncated fact":         {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningTruncated)}}, want: true},
		"mixed stale and rate":   {result: sdk.Result{Facts: []sdk.Fact{warningFact(grafana.WarningStale), warningFact(grafana.WarningRateLimited)}}, want: true},
	}
	for name, tc := range cases {
		if got := degraded(tc.result); got != tc.want {
			t.Errorf("%s: degraded() = %v, want %v", name, got, tc.want)
		}
	}
}

// TestEmptyDigestAdvancesToUnconfirmedSentinel proves a complete result without
// a usable freshness digest (or with the sentinel itself as hint) emits the
// unconfirmed sentinel advance rather than holding or matching unchanged.
func TestEmptyDigestAdvancesToUnconfirmedSentinel(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	handler := Handler{Logger: slog.New(slog.NewJSONHandler(&stderr, nil))}
	result, update := handler.finishCursor(context.Background(), sdk.Result{State: sdk.ResultComplete}, hostCursor{}, "fingerprint")
	if result.State != sdk.ResultComplete || update == nil || update.Hold || update.CursorValue != CursorUnconfirmedSentinel {
		t.Fatalf("state=%q update=%+v, want complete with unconfirmed sentinel", result.State, update)
	}
	result, update = handler.finishCursor(
		context.Background(),
		sdk.Result{State: sdk.ResultComplete, Generation: sdk.Generation{FreshnessHint: CursorUnconfirmedSentinel}},
		hostCursor{found: true, state: scopecursor.State{CursorValue: CursorUnconfirmedSentinel}},
		"fingerprint",
	)
	if result.State != sdk.ResultComplete || result.Generation.FreshnessHint != "" || update == nil || update.CursorValue != CursorUnconfirmedSentinel {
		t.Fatalf("sentinel hint state=%q hint=%q update=%+v, want cleared hint and unconfirmed sentinel", result.State, result.Generation.FreshnessHint, update)
	}
	result, update = handler.finishCursor(context.Background(), sdk.Result{State: sdk.ResultTerminal}, hostCursor{}, "fingerprint")
	if update != nil || result.State != sdk.ResultTerminal {
		t.Fatalf("terminal state=%q update=%+v, want no cursor", result.State, update)
	}
}
