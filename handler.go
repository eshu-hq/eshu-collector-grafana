// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/transport"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
	"github.com/eshu-hq/eshu-collector-grafana/grant"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

// FailureGrantDenied marks a claim terminal-failed for lack of a usable
// core-issued producer grant. The host request carries no grant field, so
// host-side admission is the operative gate; this failure fires only for a
// delivered-but-unusable grant, never for an absent one.
const FailureGrantDenied = "grant_denied"

// InstanceIDEnv names the environment variable carrying the collector
// instance this satellite is bound to. When set it takes precedence over
// the claim: the host chart sets only the generic instance env, so an
// unset variable falls back to claim.instance_id (mirroring the mimir
// satellite). Only when both are empty does the claim fail closed,
// because collecting without an instance binding would emit facts the
// host cannot attribute.
const InstanceIDEnv = "ESHU_GRAFANA_COLLECTOR_INSTANCE_ID"

// CollectorInstanceIDEnv is a deprecated alias for InstanceIDEnv.
//
// Deprecated: Use InstanceIDEnv.
const CollectorInstanceIDEnv = InstanceIDEnv

// Handler runs one claim. The zero value is usable: it reads the process
// environment, the wall clock, and the real Grafana HTTP client.
type Handler struct {
	// Getenv resolves credential environment variables; nil selects an
	// empty lookup at the call site in cmd/collector.
	Getenv func(string) string
	// Now supplies the clock; nil selects time.Now.
	Now func() time.Time
	// NewClient builds the evidence client; nil selects the HTTP client.
	NewClient grafana.ClientFactory
	// Stderr receives one bounded structured scope_cursor diagnostic line per
	// cursor decision (or ignored_invalid when an injected host_scope_cursor
	// is unusable); nil disables the line.
	Stderr io.Writer
	// Meter, when set, records the eshu_dp_grafana_* instruments on live OTEL
	// instruments (grafana.NewOTELMetricsRecorder) so the command relays them
	// in sdk.Result.Telemetry. Nil keeps DiscardMetrics. Recorder creation
	// is non-fatal: a failure falls back to DiscardMetrics.
	Meter otelmetric.Meter
	// Tracer, when set, emits the bounded grafana.observe root span and one
	// grafana.fetch child span per collection, carrying only closed-set
	// collector_kind, state, and failure_class tokens plus counts. Nil
	// selects a no-op tracer.
	Tracer trace.Tracer
	// Logger, when set, receives one bounded canonical claim log line per
	// HandleWithCursor call (state, failure class, counts). The command
	// passes the BootstrapCollector Logger, which writes JSON to stderr so
	// stdout stays pure JSON. Nil disables Handler-level logging.
	Logger *slog.Logger
}

func (h Handler) tracer() trace.Tracer {
	if h.Tracer != nil {
		return h.Tracer
	}
	return noop.NewTracerProvider().Tracer("eshu-collector-grafana")
}

// metricsRecorder returns the live OTEL recorder when a Meter is bound and
// the no-op recorder otherwise. Binding is non-fatal by design.
func (h Handler) metricsRecorder(ctx context.Context) grafana.MetricsRecorder {
	if h.Meter == nil {
		return grafana.DiscardMetrics()
	}
	recorder, err := grafana.NewOTELMetricsRecorder(h.Meter, ctx)
	if err != nil {
		return grafana.DiscardMetrics()
	}
	return recorder
}

func (h Handler) now() time.Time {
	if h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h Handler) getenv(key string) string {
	if h.Getenv != nil {
		return h.Getenv(key)
	}
	return ""
}

func (h Handler) newClient(target grafana.TargetConfig) (grafana.EvidenceClient, error) {
	if h.NewClient != nil {
		return h.NewClient(target)
	}
	return grafana.NewHTTPClient(grafana.HTTPClientConfig{
		BaseURL: target.BaseURL,
		Token:   target.Token,
		Now:     h.Now,
	})
}

// Handle collects the Grafana target named by the claim and returns the SDK
// result the host validates and commits. It delegates to HandleWithCursor and
// discards the optional cursor update: a matching, in-age host_scope_cursor
// therefore collapses the returned result to ResultUnchanged with zero facts
// while callers that need cursor continuity must call HandleWithCursor. A
// delivered grant is enforced at every emission through the claim-driven
// source: a delivered-but-unusable grant ends terminal with zero facts. It
// never returns facts together with a failure state, never lets a credential
// into a result, and echoes the claim unchanged so the host's identity check
// passes.
func (h Handler) Handle(ctx context.Context, request Request) sdk.Result {
	result, _ := h.HandleWithCursor(ctx, request)
	return result
}

// HandleWithCursor is Handle plus the optional host scope cursor update the
// entrypoint writes beside the result. The update is nil
// on every retryable or terminal result. On a clean collection (including
// complete scans carrying only informational stale or manual_provider_resource
// warnings) it advances the cursor to the content digest, or — when the digest,
// config fingerprint, digest version, and 24-hour age cap all agree with the
// host cursor — the result collapses to unchanged with zero facts. Any
// committed partial, truncated, or degraded collection advances the cursor to
// CursorUnconfirmedSentinel ("grafana-unconfirmed") so a later clean recovery
// cannot match an older digest and return unchanged.
func (h Handler) HandleWithCursor(ctx context.Context, request Request) (result sdk.Result, update *scopecursor.Update) {
	started := h.now()
	ctx, span := h.tracer().Start(ctx, "grafana.observe", trace.WithAttributes(
		attribute.String("collector_kind", CollectorKind),
	))
	defer func() {
		failureClass := resultFailureClass(result)
		span.SetAttributes(
			attribute.String("state", BoundedResultState(result.State)),
			attribute.String("failure_class", BoundedFailureClass(failureClass)),
			attribute.Int("fact_count", len(result.Facts)),
		)
		if failureClass != "" {
			span.SetStatus(codes.Error, BoundedFailureClass(failureClass))
		} else {
			span.SetStatus(codes.Ok, "")
		}
		if h.Logger != nil {
			h.Logger.InfoContext(ctx, "grafana claim handled",
				slog.String("state", BoundedResultState(result.State)),
				slog.String("failure_class", BoundedFailureClass(failureClass)),
				slog.Int("fact_count", len(result.Facts)),
				slog.Int("duration_ms", latencyMillis(h.now().Sub(started))),
			)
		}
		span.End()
	}()
	claim := request.Claim
	if claim.CollectorKind != "" && claim.CollectorKind != CollectorKind {
		return h.terminalResult(claim, started, grafana.FailureTerminal), nil
	}
	settings, host, err := parseSettings(request.Config, claim.Scope.ID, h.getenv)
	if host.invalidReason != "" {
		// An unusable cursor is ignored: collection stays full and re-arms it.
		scopecursor.LogDecision(h.Stderr, scopecursor.DecisionIgnoredInvalid, host.invalidReason)
	}
	if err != nil {
		// A claim naming a scope the config no longer carries is likely
		// stale — the host has not caught up — so it releases the claim
		// for a bounded retry instead of terminal-failing it.
		if errors.Is(err, ErrScopeNotConfigured) {
			return h.retryableResult(claim, started, grafana.FailureRetryable), nil
		}
		return h.terminalResult(claim, started, grafana.FailureTerminal), nil
	}
	var target *grafana.TargetConfig
	for i := range settings.Targets {
		if settings.Targets[i].ScopeID == strings.TrimSpace(claim.Scope.ID) {
			target = &settings.Targets[i]
			break
		}
	}
	if target == nil {
		return h.retryableResult(claim, started, grafana.FailureRetryable), nil
	}
	// The host chart sets only the generic instance env; the claim always
	// carries the instance, mirroring the mimir satellite. Prefer the
	// explicit env when set, fall back to the claim.
	instanceID := strings.TrimSpace(h.getenv(InstanceIDEnv))
	if instanceID == "" {
		instanceID = strings.TrimSpace(claim.InstanceID)
	}
	if instanceID == "" {
		return h.terminalResult(claim, started, grafana.FailureTerminal), nil
	}
	source, err := grafana.NewClaimedSource(grafana.SourceConfig{
		CollectorInstanceID: instanceID,
		Targets:             settings.Targets,
		ClientFactory:       h.newClient,
		Now:                 h.Now,
		Metrics:             h.metricsRecorder(ctx),
	})
	if err != nil {
		return h.terminalResult(claim, started, grafana.FailureTerminal), nil
	}
	fetchCtx, fetchSpan := h.tracer().Start(ctx, "grafana.fetch", trace.WithAttributes(
		attribute.String("collector_kind", CollectorKind),
	))
	collected, err := source.Collect(fetchCtx, claim, request.Grant)
	fetchSpan.SetAttributes(attribute.Int("fact_count", len(collected.Facts)))
	if err != nil {
		fetchSpan.SetStatus(codes.Error, "collect_failed")
	} else {
		fetchSpan.SetStatus(codes.Ok, "")
	}
	fetchSpan.End()
	if err != nil {
		return h.collectErrorResult(claim, started, err), nil
	}
	return h.finishCursor(collected, host, grafana.TargetConfigFingerprint(*target, instanceID))
}

// collectErrorResult maps a Collect failure onto the host retry contract. A
// grant denial is permanent — a delivered grant stays wrong, not retry — so
// it ends terminal with zero facts. Provider failures keep the classified
// retry contract.
func (h Handler) collectErrorResult(claim sdk.Claim, started time.Time, err error) sdk.Result {
	if errors.Is(err, grant.ErrDenied) {
		return h.terminalResult(claim, started, FailureGrantDenied)
	}
	var failure transport.ProviderFailure
	if errors.As(err, &failure) {
		if failure.TerminalFailure() {
			return h.terminalResult(claim, started, failure.FailureClass())
		}
		return h.retryableResult(claim, started, failure.FailureClass())
	}
	return h.terminalResult(claim, started, grafana.FailureTerminal)
}

func (h Handler) terminalResult(claim sdk.Claim, started time.Time, class string) sdk.Result {
	return sdk.Result{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		State:           sdk.ResultTerminal,
		Claim:           claim,
		Generation: sdk.Generation{
			ID:         claim.GenerationID,
			ObservedAt: started,
		},
		Statuses: []sdk.Status{{
			Class:           sdk.StatusFailure,
			FailureClass:    class,
			SourceLatencyMS: latencyMillis(h.now().Sub(started)),
		}},
	}
}

func (h Handler) retryableResult(claim sdk.Claim, started time.Time, class string) sdk.Result {
	result := h.terminalResult(claim, started, class)
	result.State = sdk.ResultRetryable
	return result
}

// BoundedResultState maps a result state onto its closed set; anything
// else records as "unknown".
func BoundedResultState(state sdk.ResultState) string {
	switch state {
	case sdk.ResultComplete, sdk.ResultPartial, sdk.ResultUnchanged, sdk.ResultRetryable, sdk.ResultTerminal:
		return string(state)
	default:
		return "unknown"
	}
}

// BoundedFailureClass maps a failure class onto its closed set: "" is
// "none", the five known classes survive, anything else is "unknown".
func BoundedFailureClass(class string) string {
	switch strings.TrimSpace(class) {
	case "":
		return "none"
	case grafana.FailureRetryable, grafana.FailureRateLimited, grafana.FailureAuthDenied, grafana.FailureTerminal, FailureGrantDenied:
		return strings.TrimSpace(class)
	default:
		return "unknown"
	}
}

// resultFailureClass returns the first failure-class status token on the
// result, or "" when the claim carries none.
func resultFailureClass(result sdk.Result) string {
	for _, status := range result.Statuses {
		if status.FailureClass != "" {
			return status.FailureClass
		}
	}
	return ""
}

func latencyMillis(d time.Duration) int {
	ms := d.Milliseconds()
	if ms < 0 {
		return 0
	}
	if ms > 1<<31-1 {
		return 1<<31 - 1
	}
	return int(ms)
}
