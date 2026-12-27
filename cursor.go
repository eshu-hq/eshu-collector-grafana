// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

const (
	// CursorDigestVersion names the freshness-digest algorithm the host
	// scope cursor is bound to. Bump it whenever contentFreshnessHint's
	// covered inputs change so an old cursor can never suppress a collection.
	CursorDigestVersion = "grafana-cursor-v1"
	// CursorBackstopMaxAge is the age cap: a cursor whose last full emit is
	// at least this old forces a full collection even when nothing changed.
	CursorBackstopMaxAge = 24 * time.Hour
)

// Closed reason tokens carried on scope_cursor stderr diagnostics.
const (
	cursorReasonGuardMismatch  = "guard_mismatch"
	cursorReasonAgeCap         = "age_cap"
	cursorReasonContentChanged = "content_changed"
)

// hostCursor is the host-injected cursor state for one claim, extracted from
// Request.Config["host_scope_cursor"]. found is false when the key was absent,
// null, or unusable; invalidReason is non-empty only for an unusable value.
type hostCursor struct {
	state         scopecursor.State
	found         bool
	invalidReason string
}

// cursorDecision is the closed outcome of comparing the fresh content digest
// with the host cursor.
type cursorDecision struct {
	decision scopecursor.Decision
	reason   string
}

// finishCursor turns a successfully collected result into the wire result and
// cursor update. A degraded collection (partial, truncated, any coverage
// warning, or no digest) always holds the cursor so a bounded read can never
// mark the scope unchanged. A clean collection whose digest equals the cursor
// under matching guards and inside the age cap collapses to an unchanged
// result with zero facts; every other clean collection emits in full and
// advances the cursor.
func (h Handler) finishCursor(
	collected sdk.Result,
	host hostCursor,
	configFingerprint string,
) (sdk.Result, *scopecursor.Update) {
	switch collected.State {
	case sdk.ResultComplete:
	case sdk.ResultPartial:
		return h.holdCursor(collected)
	default:
		return collected, nil
	}
	hint := collected.Generation.FreshnessHint
	if hint == "" || configFingerprint == "" || degraded(collected) {
		return h.holdCursor(collected)
	}
	now := h.now()
	decision := classifyCursor(host, configFingerprint, now, hint)
	h.logCursor(host, decision)
	if decision.decision == scopecursor.DecisionUnchanged {
		fullAt, _ := time.Parse(time.RFC3339, host.state.Metadata[scopecursor.MetaFullAt])
		return unchangedResult(collected), &scopecursor.Update{
			CursorValue: hint,
			Metadata:    scopecursor.NewMetadata(configFingerprint, CursorDigestVersion, fullAt, nil),
		}
	}
	return collected, &scopecursor.Update{
		CursorValue: hint,
		Metadata:    scopecursor.NewMetadata(configFingerprint, CursorDigestVersion, now, nil),
	}
}

func (h Handler) holdCursor(collected sdk.Result) (sdk.Result, *scopecursor.Update) {
	scopecursor.LogDecision(h.Stderr, scopecursor.DecisionHeld, "")
	return collected, scopecursor.Hold()
}

// logCursor emits one bounded diagnostic per claim. An unusable host cursor was
// already reported as ignored_invalid when the config was parsed, so it gets no
// second line.
func (h Handler) logCursor(host hostCursor, decision cursorDecision) {
	if host.invalidReason != "" {
		return
	}
	scopecursor.LogDecision(h.Stderr, decision.decision, decision.reason)
}

// classifyCursor compares the fresh digest with the host cursor.
func classifyCursor(host hostCursor, configFingerprint string, now time.Time, hint string) cursorDecision {
	switch {
	case !host.found:
		return cursorDecision{decision: scopecursor.DecisionMiss}
	case !scopecursor.GuardMatch(host.state, configFingerprint, CursorDigestVersion):
		return cursorDecision{decision: scopecursor.DecisionMiss, reason: cursorReasonGuardMismatch}
	case scopecursor.BackstopDue(host.state, now, CursorBackstopMaxAge):
		return cursorDecision{decision: scopecursor.DecisionBackstopForced, reason: cursorReasonAgeCap}
	case host.state.CursorValue != hint:
		return cursorDecision{decision: scopecursor.DecisionAdvanced, reason: cursorReasonContentChanged}
	default:
		return cursorDecision{decision: scopecursor.DecisionUnchanged}
	}
}

// degraded reports whether a complete-state result still carries partial or
// warning evidence: a coverage_warning fact (permission-hidden, rate-limited,
// unsupported, or partial classes) or a partial/warning status.
func degraded(result sdk.Result) bool {
	for _, fact := range result.Facts {
		if fact.Kind == grafana.KindCoverageWarning {
			return true
		}
	}
	for _, status := range result.Statuses {
		if status.Partial || status.WarningCount > 0 || status.Class == sdk.StatusWarning {
			return true
		}
	}
	return false
}

// unchangedResult collapses a clean collection to the host's unchanged
// contract: zero facts, one progress status, the claim and freshness hint
// echoed.
func unchangedResult(collected sdk.Result) sdk.Result {
	collected.State = sdk.ResultUnchanged
	collected.Facts = nil
	collected.Statuses = []sdk.Status{{Class: sdk.StatusProgress, FactCount: 0}}
	return collected
}
