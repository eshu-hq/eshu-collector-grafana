// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"context"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/scopecursor"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
)

const (
	// CursorDigestVersion names the freshness-digest algorithm the host
	// scope cursor is bound to. Bump it whenever contentFreshnessHint's
	// covered inputs change so an old cursor can never suppress a collection.
	CursorDigestVersion = "grafana-cursor-v1"
	// CursorBackstopMaxAge is the age cap: a cursor whose last full emit is
	// at least this old forces a full collection even when nothing changed.
	CursorBackstopMaxAge = 24 * time.Hour
	// CursorUnconfirmedSentinel is the cursor_value emitted on any committed
	// partial or degraded collection. Advancing to this sentinel overwrites
	// any prior clean digest in collector_scope_cursors so a later clean
	// recovery cannot match the older digest and return unchanged while the
	// graph is stranded on degraded evidence.
	CursorUnconfirmedSentinel = "grafana-unconfirmed"
)

// Closed reason tokens passed to scopecursor.LogDecisionContext.
// Under eshu-sdk/collector/scopecursor v0.6.0, LogDecisionContext preserves
// only the SDK InvalidReason* tokens on scope_cursor stderr records and
// normalizes all non-InvalidReason* cursor reasons (including these four)
// to "other".
const (
	cursorReasonGuardMismatch  = "guard_mismatch"
	cursorReasonAgeCap         = "age_cap"
	cursorReasonContentChanged = "content_changed"
	cursorReasonUnconfirmed    = "unconfirmed"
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
// cursor update. A degraded collection (partial, truncated, any degrading
// coverage warning, or no usable digest) always advances the cursor to
// CursorUnconfirmedSentinel so it overwrites any earlier clean digest in the
// host cursor store without allowing a subsequent claim to match unchanged.
// Complete scans carrying only informational domain warnings (stale,
// manual_provider_resource) are covered by contentFreshnessHint and remain
// eligible to advance and short-circuit to unchanged when nothing changed.
func (h Handler) finishCursor(
	ctx context.Context,
	collected sdk.Result,
	host hostCursor,
	configFingerprint string,
) (sdk.Result, *scopecursor.Update) {
	switch collected.State {
	case sdk.ResultComplete:
	case sdk.ResultPartial:
		return h.unconfirmedCursor(ctx, collected, host)
	default:
		return collected, nil
	}
	hint := collected.Generation.FreshnessHint
	if hint == "" || hint == CursorUnconfirmedSentinel || configFingerprint == "" || degraded(collected) {
		return h.unconfirmedCursor(ctx, collected, host)
	}
	now := h.now()
	decision := classifyCursor(host, configFingerprint, now, hint)
	h.logCursor(ctx, host, decision)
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

// unconfirmedCursor emits an explicit sentinel advance for any committed
// partial or degraded result. It never copies a stale clean digest into
// generation.freshness_hint and clears the hint if it matches the stored host
// cursor or the sentinel itself.
func (h Handler) unconfirmedCursor(ctx context.Context, collected sdk.Result, host hostCursor) (sdk.Result, *scopecursor.Update) {
	if collected.Generation.FreshnessHint == CursorUnconfirmedSentinel ||
		(host.found && host.state.CursorValue != "" && collected.Generation.FreshnessHint == host.state.CursorValue) {
		collected.Generation.FreshnessHint = ""
	}
	h.logCursor(ctx, host, cursorDecision{
		decision: scopecursor.DecisionAdvanced,
		reason:   cursorReasonUnconfirmed,
	})
	return collected, &scopecursor.Update{CursorValue: CursorUnconfirmedSentinel}
}

// logCursor emits one bounded diagnostic per claim through h.Logger when wired.
// An unusable host cursor was already reported as ignored_invalid when the
// config was parsed, so it gets no second line.
func (h Handler) logCursor(ctx context.Context, host hostCursor, decision cursorDecision) {
	if host.invalidReason != "" {
		return
	}
	scopecursor.LogDecisionContext(ctx, h.Logger, decision.decision, decision.reason)
}

// classifyCursor compares the fresh digest with the host cursor. A stored
// unconfirmed sentinel always misses even if metadata guards were populated.
func classifyCursor(host hostCursor, configFingerprint string, now time.Time, hint string) cursorDecision {
	switch {
	case !host.found:
		return cursorDecision{decision: scopecursor.DecisionMiss}
	case host.state.CursorValue == CursorUnconfirmedSentinel:
		return cursorDecision{decision: scopecursor.DecisionMiss, reason: cursorReasonUnconfirmed}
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

// isInformationalWarningFact reports whether a coverage_warning fact carries
// one of the two domain-only informational warning kinds covered by
// contentFreshnessHint. Any missing, non-string, or unrecognized warning_kind
// fails closed as false (degraded).
func isInformationalWarningFact(fact sdk.Fact) bool {
	kind, ok := fact.Payload["warning_kind"].(string)
	if !ok {
		return false
	}
	switch kind {
	case grafana.WarningStale, grafana.WarningManualProviderResource:
		return true
	default:
		return false
	}
}

// degraded reports whether a complete-state result carries collection
// degradation evidence: any coverage_warning fact other than informational
// domain-only warnings (stale, manual_provider_resource), any partial or
// failure status, or any warning status/count not strictly accounted for by
// those informational warning facts.
func degraded(result sdk.Result) bool {
	infoWarnings := 0
	for _, fact := range result.Facts {
		if fact.Kind != grafana.KindCoverageWarning {
			continue
		}
		if !isInformationalWarningFact(fact) {
			return true
		}
		infoWarnings++
	}
	reportedWarnings := 0
	hasWarningStatus := false
	for _, status := range result.Statuses {
		if status.Partial || status.Class == sdk.StatusFailure || status.WarningCount < 0 {
			return true
		}
		if status.Class == sdk.StatusWarning {
			hasWarningStatus = true
		}
		reportedWarnings += status.WarningCount
	}
	if reportedWarnings > 0 && reportedWarnings != infoWarnings {
		return true
	}
	if hasWarningStatus && (infoWarnings == 0 || reportedWarnings != infoWarnings) {
		return true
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
