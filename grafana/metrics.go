// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"time"
)

// MetricsRecorder is the host-wired seam for collector telemetry. The
// in-tree producer records eshu_dp_grafana_* signals on core-owned
// instruments; those instruments stay core-owned after extraction. The
// extracted producer records the same call sites against this minimal
// interface so a host can adapt them to its own signals. A nil recorder
// disables recording. DiscardMetrics returns the no-op recorder.
type MetricsRecorder interface {
	// RecordFetch records one bounded provider request and its latency.
	RecordFetch(ctx context.Context, provider string, statusClass string, latency time.Duration)
	// RecordRateLimited records provider-throttled requests.
	RecordRateLimited(ctx context.Context, provider string, count int)
	// RecordFactsEmitted records emitted facts by kind.
	RecordFactsEmitted(ctx context.Context, provider string, counts map[string]int64)
	// RecordRedactions records metadata-only redactions applied.
	RecordRedactions(ctx context.Context, provider string, count int)
	// RecordRetries records provider request retries.
	RecordRetries(ctx context.Context, provider string, count int)
}

type discardMetrics struct{}

// DiscardMetrics returns the no-op MetricsRecorder.
func DiscardMetrics() MetricsRecorder {
	return discardMetrics{}
}

func (discardMetrics) RecordFetch(context.Context, string, string, time.Duration)   {}
func (discardMetrics) RecordRateLimited(context.Context, string, int)               {}
func (discardMetrics) RecordFactsEmitted(context.Context, string, map[string]int64) {}
func (discardMetrics) RecordRedactions(context.Context, string, int)                {}
func (discardMetrics) RecordRetries(context.Context, string, int)                   {}

func (s *ClaimedSource) metrics() MetricsRecorder {
	if s == nil || s.recorder == nil {
		return DiscardMetrics()
	}
	return s.recorder
}

func (s *ClaimedSource) recordFetch(ctx context.Context, target TargetConfig, statusClass string, startedAt time.Time) {
	s.metrics().RecordFetch(ctx, target.Provider, statusClass, s.currentTime().Sub(startedAt))
}

func (s *ClaimedSource) recordRateLimit(ctx context.Context, target TargetConfig, failure ProviderFailure) {
	if failure.FailureClass() != FailureRateLimited {
		return
	}
	s.recordRateLimits(ctx, target, 1)
}

func (s *ClaimedSource) recordRateLimits(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRateLimited(ctx, target.Provider, count)
}

func (s *ClaimedSource) recordFacts(ctx context.Context, target TargetConfig, facts []emittedFact) {
	if len(facts) == 0 {
		return
	}
	counts := map[string]int64{}
	for _, fact := range facts {
		counts[fact.Kind]++
	}
	s.metrics().RecordFactsEmitted(ctx, target.Provider, counts)
}

func (s *ClaimedSource) recordRedactions(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRedactions(ctx, target.Provider, count)
}

func (s *ClaimedSource) recordRetries(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRetries(ctx, target.Provider, count)
}
