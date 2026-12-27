// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

// simulateHostCursorStore mirrors extensionhost/scope_cursor.go:
// hold=true (or nil) leaves the stored cursor row untouched at the prior value,
// while hold=false overwrites the stored cursor row with the emitted update.
func simulateHostCursorStore(stored *scopecursor.Update, emitted *scopecursor.Update) *scopecursor.Update {
	if emitted == nil || emitted.Hold {
		return stored
	}
	return emitted
}

// hostCursorConfigExact mirrors extensionhost.scopeCursorConfigValue: empty
// optional fields (including empty metadata) are omitted from host_scope_cursor.
func hostCursorConfigExact(stored *scopecursor.Update, casVersion int64, updatedAt time.Time) map[string]any {
	config := testConfig()
	if stored == nil {
		return config
	}
	cursor := map[string]any{
		"cas_version": float64(casVersion),
		"updated_at":  updatedAt.UTC().Format(time.RFC3339),
	}
	if stored.CursorValue != "" {
		cursor["cursor_value"] = stored.CursorValue
	}
	if stored.ETag != "" {
		cursor["etag"] = stored.ETag
	}
	if stored.Serial != "" {
		cursor["serial"] = stored.Serial
	}
	if stored.WatermarkAt != "" {
		cursor["watermark_at"] = stored.WatermarkAt
	}
	if len(stored.Metadata) > 0 {
		meta := make(map[string]any, len(stored.Metadata))
		for k, v := range stored.Metadata {
			meta[k] = v
		}
		cursor["metadata"] = meta
	}
	config["host_scope_cursor"] = cursor
	return config
}

// TestCleanDegradedCleanRecoveryNeverReturnsUnchanged proves the binding
// arbiter-eshu stale-cursor sentinel ruling:
// Claim 1 (clean A) -> Claim 2 (degraded/partial B) -> Claim 3 (clean A).
// Claim 2 MUST overwrite the stored cursor with grafana-unconfirmed rather than
// holding Claim 1's digest, so Claim 3 emits clean A in full and never strands
// the graph on degraded B by returning ResultUnchanged.
func TestCleanDegradedCleanRecoveryNeverReturnsUnchanged(t *testing.T) {
	t.Parallel()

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
		"permission_hidden": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: grafana.ResourceClassDashboard, ResourceID: "dash-9", Reason: grafana.WarningPermissionHidden}}
			},
			wantState: sdk.ResultComplete,
		},
		"rate_limited": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: grafana.ResourceClassAlertRule, Reason: grafana.WarningRateLimited}}
			},
			wantState: sdk.ResultComplete,
		},
		"unsupported": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: grafana.ResourceClassContactPoint, Reason: grafana.WarningUnsupported}}
			},
			wantState: sdk.ResultComplete,
		},
		"partial_warning": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: grafana.ResourceClassDashboard, Reason: grafana.WarningPartial}}
			},
			wantState: sdk.ResultComplete,
		},
		"truncated_warning": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: grafana.ResourceClassDashboard, Reason: grafana.WarningTruncated}}
			},
			wantState: sdk.ResultComplete,
		},
		"unknown_warning": {
			mutate: func(s *grafana.CollectionResult) {
				s.Warnings = []grafana.Warning{{ResourceClass: grafana.ResourceClassDashboard, Reason: "new_unknown_degradation"}}
			},
			wantState: sdk.ResultComplete,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Claim 1: clean A commits and advances stored cursor to digest(A).
			t1 := cursorNow
			claim1 := runCursor(t, stubSnapshot(), testConfig(), t1, nil)
			if claim1.result.State != sdk.ResultComplete || len(claim1.result.Facts) == 0 {
				t.Fatalf("claim1 state=%q facts=%d, want full complete", claim1.result.State, len(claim1.result.Facts))
			}
			stored := simulateHostCursorStore(nil, claim1.update)
			if stored == nil || stored.CursorValue != claim1.result.Generation.FreshnessHint {
				t.Fatalf("stored after claim1 = %+v, want digest(A)", stored)
			}

			// Claim 2: degraded/partial B commits and overwrites stored cursor with sentinel.
			t2 := t1.Add(time.Hour)
			degradedSnap := stubSnapshot()
			tc.mutate(&degradedSnap)
			claim2 := runCursor(t, degradedSnap, hostCursorConfigExact(stored, 1, t1), t2, nil)
			if claim2.result.State != tc.wantState || len(claim2.result.Facts) == 0 {
				t.Fatalf("claim2 state=%q facts=%d, want %s with facts", claim2.result.State, len(claim2.result.Facts), tc.wantState)
			}
			if claim2.result.Generation.FreshnessHint == claim1.result.Generation.FreshnessHint {
				t.Fatalf("claim2 freshness_hint = %q, must not copy stale clean digest(A)", claim2.result.Generation.FreshnessHint)
			}
			if claim2.result.Generation.FreshnessHint == CursorUnconfirmedSentinel {
				t.Fatalf("claim2 freshness_hint = %q, must not be sentinel", claim2.result.Generation.FreshnessHint)
			}
			if claim2.update == nil || claim2.update.Hold || claim2.update.CursorValue != CursorUnconfirmedSentinel ||
				claim2.update.ETag != "" || claim2.update.Serial != "" || claim2.update.WatermarkAt != "" || len(claim2.update.Metadata) != 0 {
				t.Errorf("claim2 cursor = %+v, want exact grafana-unconfirmed advance", claim2.update)
			}
			claim2.wantDecision(t, scopecursor.DecisionAdvanced, cursorReasonUnconfirmed)
			stored = simulateHostCursorStore(stored, claim2.update)

			// Claim 3: clean A recovers; must emit full facts and NOT ResultUnchanged.
			t3 := t2.Add(time.Hour)
			claim3 := runCursor(t, stubSnapshot(), hostCursorConfigExact(stored, 2, t2), t3, nil)
			if claim3.result.State != sdk.ResultComplete || len(claim3.result.Facts) == 0 {
				t.Fatalf("claim3 state=%q facts=%d, want full complete recovery (not unchanged)", claim3.result.State, len(claim3.result.Facts))
			}
			claim3.wantDecision(t, scopecursor.DecisionMiss, cursorReasonUnconfirmed)
			if claim3.update == nil || claim3.update.Hold || claim3.update.CursorValue != claim1.result.Generation.FreshnessHint {
				t.Fatalf("claim3 cursor = %+v, want re-armed digest(A)", claim3.update)
			}
			if claim3.update.Metadata[scopecursor.MetaFullAt] != t3.Format(time.RFC3339) {
				t.Fatalf("claim3 full_at = %q, want %q", claim3.update.Metadata[scopecursor.MetaFullAt], t3.Format(time.RFC3339))
			}
		})
	}
}

// TestUnconfirmedSentinelNeverMatchesUnchanged proves the sentinel cannot match
// as unchanged on a repeat degraded claim, even if guards were synthetically
// populated, and that degraded claims never echo a stale clean digest into
// generation.freshness_hint.
func TestUnconfirmedSentinelNeverMatchesUnchanged(t *testing.T) {
	t.Parallel()

	first := firstAdvance(t, stubSnapshot())

	t.Run("repeat degraded claim stays degraded and re-emits sentinel", func(t *testing.T) {
		t.Parallel()
		sentinel := &scopecursor.Update{CursorValue: CursorUnconfirmedSentinel}
		degradedSnap := stubSnapshot()
		degradedSnap.Stats.Partial = true
		run := runCursor(t, degradedSnap, hostCursorConfigExact(sentinel, 2, cursorNow), cursorNow.Add(time.Hour), nil)
		if run.result.State != sdk.ResultPartial || len(run.result.Facts) == 0 {
			t.Fatalf("state=%q facts=%d, want partial with facts", run.result.State, len(run.result.Facts))
		}
		if run.update == nil || run.update.Hold || run.update.CursorValue != CursorUnconfirmedSentinel {
			t.Fatalf("cursor = %+v, want unconfirmed sentinel", run.update)
		}
		run.wantDecision(t, scopecursor.DecisionAdvanced, cursorReasonUnconfirmed)
	})

	t.Run("synthetic sentinel with matching guards still forces full emit", func(t *testing.T) {
		t.Parallel()
		config := hostCursorConfig(first.update, func(c map[string]any) {
			c["cursor_value"] = CursorUnconfirmedSentinel
		})
		run := runCursor(t, stubSnapshot(), config, cursorNow.Add(time.Hour), nil)
		if run.result.State != sdk.ResultComplete || len(run.result.Facts) == 0 {
			t.Fatalf("state=%q facts=%d, want full complete emit", run.result.State, len(run.result.Facts))
		}
		run.wantDecision(t, scopecursor.DecisionMiss, cursorReasonUnconfirmed)
	})

	t.Run("degraded finishCursor clears freshness_hint matching prior clean digest", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		handler := Handler{Stderr: &stderr}
		staleDigest := first.result.Generation.FreshnessHint
		collected := sdk.Result{
			State:      sdk.ResultPartial,
			Generation: sdk.Generation{FreshnessHint: staleDigest},
			Statuses:   []sdk.Status{{Class: sdk.StatusWarning, Partial: true}},
		}
		host := hostCursor{found: true, state: scopecursor.State{CursorValue: staleDigest}}
		result, update := handler.finishCursor(collected, host, "fingerprint")
		if result.Generation.FreshnessHint != "" {
			t.Fatalf("degraded freshness_hint = %q, want empty instead of stale clean digest", result.Generation.FreshnessHint)
		}
		if update == nil || update.Hold || update.CursorValue != CursorUnconfirmedSentinel {
			t.Fatalf("update = %+v, want unconfirmed sentinel", update)
		}
	})

	t.Run("degraded claim with malformed host cursor emits single ignored_invalid line", func(t *testing.T) {
		t.Parallel()
		degradedSnap := stubSnapshot()
		degradedSnap.Stats.Partial = true
		config := testConfig()
		config["host_scope_cursor"] = "not-an-object"
		run := runCursor(t, degradedSnap, config, cursorNow, nil)
		run.wantDecision(t, scopecursor.DecisionIgnoredInvalid, scopecursor.InvalidReasonNotObject)
		if run.update == nil || run.update.Hold || run.update.CursorValue != CursorUnconfirmedSentinel {
			t.Fatalf("cursor = %+v, want unconfirmed sentinel", run.update)
		}
	})
}

// TestInformationalWarningsAdvanceAndShortCircuitUnchanged proves complete
// scans emitting only WarningStale or WarningManualProviderResource advance the
// cursor and reach ResultUnchanged when unchanged, move the digest when the
// informational warnings change, and fail closed to grafana-unconfirmed when
// any degrading warning is present.
func TestInformationalWarningsAdvanceAndShortCircuitUnchanged(t *testing.T) {
	t.Parallel()

	staleConfig := func(stored *scopecursor.Update, cas int64, updated time.Time) map[string]any {
		cfg := hostCursorConfigExact(stored, cas, updated)
		cfg["targets"].([]any)[0].(map[string]any)["stale_after"] = "24h"
		return cfg
	}

	staleSnap := func(resourceID string) grafana.CollectionResult {
		snap := stubSnapshot()
		snap.Resources[0].FreshnessState = grafana.FreshnessStale
		snap.Resources[0].Outcome = grafana.OutcomeStale
		snap.Warnings = []grafana.Warning{{
			ResourceClass: grafana.ResourceClassDashboard,
			ResourceID:    resourceID,
			Reason:        grafana.WarningStale,
		}}
		return snap
	}

	t.Run("WarningStale advances then returns unchanged then advances on change", func(t *testing.T) {
		t.Parallel()

		t1 := cursorNow
		claim1 := runCursor(t, staleSnap("dashboard-uid-1"), staleConfig(nil, 0, time.Time{}), t1, nil)
		claim1.wantDecision(t, scopecursor.DecisionMiss, "")
		if claim1.result.State != sdk.ResultComplete || len(claim1.result.Facts) == 0 {
			t.Fatalf("claim1 state=%q facts=%d, want full complete", claim1.result.State, len(claim1.result.Facts))
		}
		if claim1.update == nil || claim1.update.Hold || claim1.update.CursorValue != claim1.result.Generation.FreshnessHint {
			t.Fatalf("claim1 cursor = %+v, want clean digest advance", claim1.update)
		}

		t2 := t1.Add(time.Hour)
		claim2 := runCursor(t, staleSnap("dashboard-uid-1"), staleConfig(claim1.update, 1, t1), t2, nil)
		claim2.wantDecision(t, scopecursor.DecisionUnchanged, "")
		if claim2.result.State != sdk.ResultUnchanged || len(claim2.result.Facts) != 0 {
			t.Fatalf("claim2 state=%q facts=%d, want unchanged with zero facts", claim2.result.State, len(claim2.result.Facts))
		}
		if claim2.update == nil || claim2.update.CursorValue != claim1.update.CursorValue ||
			claim2.update.Metadata[scopecursor.MetaFullAt] != t1.Format(time.RFC3339) {
			t.Fatalf("claim2 cursor = %+v, want preserved digest and original full_at", claim2.update)
		}

		// Stale warning set changes -> digest moves -> full emit.
		t3 := t2.Add(time.Hour)
		changedSnap := staleSnap("dashboard-uid-1")
		changedSnap.Warnings = append(changedSnap.Warnings, grafana.Warning{
			ResourceClass: grafana.ResourceClassAlertRule,
			ResourceID:    "alert-rule-uid-1",
			Reason:        grafana.WarningStale,
		})
		claim3 := runCursor(t, changedSnap, staleConfig(claim2.update, 2, t2), t3, nil)
		claim3.wantDecision(t, scopecursor.DecisionAdvanced, cursorReasonContentChanged)
		if claim3.result.State != sdk.ResultComplete || len(claim3.result.Facts) == 0 {
			t.Fatalf("claim3 state=%q facts=%d, want full emit after stale warning change", claim3.result.State, len(claim3.result.Facts))
		}
		if claim3.update == nil || claim3.update.CursorValue == claim1.update.CursorValue ||
			claim3.update.CursorValue != claim3.result.Generation.FreshnessHint {
			t.Fatalf("claim3 cursor = %+v, want advance to new digest", claim3.update)
		}
	})

	t.Run("WarningManualProviderResource advances and reaches unchanged", func(t *testing.T) {
		t.Parallel()

		snap := stubSnapshot()
		snap.Warnings = []grafana.Warning{
			{ResourceClass: grafana.ResourceClassDashboard, ResourceID: "dashboard-uid-1", Reason: grafana.WarningManualProviderResource},
			{ResourceClass: grafana.ResourceClassAlertRule, ResourceID: "alert-rule-uid-1", Reason: grafana.WarningStale},
		}
		claim1 := runCursor(t, snap, testConfig(), cursorNow, nil)
		if claim1.result.State != sdk.ResultComplete || claim1.update == nil || claim1.update.CursorValue != claim1.result.Generation.FreshnessHint {
			t.Fatalf("claim1 state=%q cursor=%+v, want complete digest advance", claim1.result.State, claim1.update)
		}
		claim2 := runCursor(t, snap, hostCursorConfigExact(claim1.update, 1, cursorNow), cursorNow.Add(time.Hour), nil)
		if claim2.result.State != sdk.ResultUnchanged || len(claim2.result.Facts) != 0 {
			t.Fatalf("claim2 state=%q facts=%d, want unchanged", claim2.result.State, len(claim2.result.Facts))
		}
	})

	t.Run("degrading warnings mixed with stale emit grafana-unconfirmed", func(t *testing.T) {
		t.Parallel()

		for _, degradingReason := range []string{grafana.WarningRateLimited, grafana.WarningTruncated} {
			snap := staleSnap("dashboard-uid-1")
			snap.Warnings = append(snap.Warnings, grafana.Warning{
				ResourceClass: grafana.ResourceClassAlertRule,
				Reason:        degradingReason,
			})
			run := runCursor(t, snap, staleConfig(nil, 0, time.Time{}), cursorNow, nil)
			if run.update == nil || run.update.Hold || run.update.CursorValue != CursorUnconfirmedSentinel {
				t.Fatalf("%s: cursor = %+v, want grafana-unconfirmed", degradingReason, run.update)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(run.wire, &top); err != nil {
				t.Fatalf("decode wire: %v", err)
			}
			if string(top["cursor"]) != `{"cursor_value":"grafana-unconfirmed"}` {
				t.Fatalf("%s: wire cursor = %s, want grafana-unconfirmed", degradingReason, top["cursor"])
			}
		}
	})
}
