// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func assertContentDigestFreshnessHint(t *testing.T, hint string) {
	t.Helper()
	const prefix = "grafana_observed_metadata:"
	if !strings.HasPrefix(hint, prefix) {
		t.Fatalf("Generation.FreshnessHint = %q, want prefix %q", hint, prefix)
	}
	digest := strings.TrimPrefix(hint, prefix)
	if len(digest) != 64 {
		t.Fatalf("Generation.FreshnessHint digest = %q (len %d), want 64 hex chars", digest, len(digest))
	}
	for _, r := range digest {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("Generation.FreshnessHint digest %q contains non-lowercase-hex char %q", digest, r)
		}
	}
}

func richSnapshot(observedAt time.Time) CollectionResult {
	return CollectionResult{
		Resources: []Resource{
			{
				Class:     ResourceClassFolder,
				ID:        10,
				UID:       "folder-uid-1",
				Title:     "Payments",
				UpdatedAt: time.Date(2026, 5, 16, 9, 0, 0, 0, time.UTC),
			},
			{
				Class:       ResourceClassDashboard,
				ID:          42,
				UID:         "dashboard-uid-1",
				Title:       "Checkout overview",
				FolderUID:   "folder-uid-1",
				URL:         "/d/dashboard-uid-1/checkout",
				URLRedacted: true,
				UpdatedAt:   time.Date(2026, 5, 16, 10, 0, 0, 0, time.UTC),
			},
			{
				Class:          ResourceClassDatasource,
				ID:             7,
				UID:            "ds-uid-1",
				Name:           "Prometheus prod",
				DatasourceType: "prometheus",
				URLRedacted:    true,
			},
		},
		Rules: []AlertRule{
			{
				UID:                "alert-rule-uid-1",
				Title:              "High error rate",
				FolderUID:          "folder-uid-1",
				DatasourceUID:      "ds-uid-1",
				RuleGroup:          "checkout",
				UpdatedAt:          time.Date(2026, 5, 16, 10, 30, 0, 0, time.UTC),
				QueryModelRedacted: true,
			},
			{
				UID:                  "alert-rule-uid-2",
				Title:                "Latency budget burn",
				FolderUID:            "folder-uid-1",
				DatasourceUID:        "ds-uid-1",
				RuleGroup:            "checkout",
				UpdatedAt:            time.Date(2026, 5, 16, 10, 45, 0, 0, time.UTC),
				ContactPointRedacted: true,
			},
		},
		Warnings: []Warning{
			{
				ResourceClass: ResourceClassDashboard,
				ResourceID:    "dashboard-uid-1",
				Reason:        WarningManualProviderResource,
			},
			{
				ResourceClass: ResourceClassAlertRule,
				ResourceID:    "alert-rule-uid-2",
				Reason:        WarningStale,
			},
		},
		ObservedAt: observedAt,
		Stats: CollectionStats{
			PagesFetched: 3,
		},
	}
}

func TestCollectFreshnessHintHasContentDigestFormat(t *testing.T) {
	t.Parallel()

	source := testSource(t, stubClient{result: stubSnapshot()})
	got, err := source.Collect(context.Background(), testClaim(), testGrant())
	if err != nil {
		t.Fatalf("Collect() error = %v, want nil", err)
	}
	assertContentDigestFreshnessHint(t, got.Generation.FreshnessHint)
}

func TestCollectFreshnessHintStableAcrossRunsAndObservationOrder(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 5, 16, 11, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 5, 16, 12, 15, 30, 0, time.UTC)

	first := richSnapshot(t1)
	second := richSnapshot(t2)
	// Reverse every observed slice to prove order-independent stability.
	second.Resources = []Resource{second.Resources[2], second.Resources[0], second.Resources[1]}
	second.Rules = []AlertRule{second.Rules[1], second.Rules[0]}
	second.Warnings = []Warning{second.Warnings[1], second.Warnings[0]}

	claim1 := testClaim()
	claim1.GenerationID = "grafana:generation-9"
	claim1.SourceRunID = "run-1"
	claim1.WorkItemID = "work-1"
	claim1.FencingToken = "fencing-7"

	claim2 := testClaim()
	claim2.GenerationID = "grafana:generation-10"
	claim2.SourceRunID = "run-2"
	claim2.WorkItemID = "work-2"
	claim2.FencingToken = "fencing-8"

	res1, err := testSource(t, stubClient{result: first}).Collect(context.Background(), claim1, testGrant())
	if err != nil {
		t.Fatalf("first Collect() error = %v, want nil", err)
	}
	res2, err := testSource(t, stubClient{result: second}).Collect(context.Background(), claim2, testGrant())
	if err != nil {
		t.Fatalf("second Collect() error = %v, want nil", err)
	}

	assertContentDigestFreshnessHint(t, res1.Generation.FreshnessHint)
	if res1.Generation.FreshnessHint != res2.Generation.FreshnessHint {
		t.Fatalf(
			"FreshnessHint drifted across identical observations:\n run 1: %s\n run 2: %s",
			res1.Generation.FreshnessHint,
			res2.Generation.FreshnessHint,
		)
	}

	// Emitted fact payloads must retain their own per-run metadata untouched.
	for _, fact := range res1.Facts {
		if got, _ := fact.Payload["generation_id"].(string); got != claim1.GenerationID {
			t.Errorf("fact %q payload generation_id = %q, want %q", fact.Kind, got, claim1.GenerationID)
		}
		if got, _ := fact.Payload["observed_at"].(string); got != t1.Format(time.RFC3339Nano) {
			t.Errorf("fact %q payload observed_at = %q, want %q", fact.Kind, got, t1.Format(time.RFC3339Nano))
		}
	}
}

func TestCollectFreshnessHintChangesWhenObservationChanges(t *testing.T) {
	t.Parallel()

	observedAt := time.Date(2026, 5, 16, 11, 0, 0, 0, time.UTC)
	baseRes, err := testSource(t, stubClient{result: richSnapshot(observedAt)}).Collect(
		context.Background(),
		testClaim(),
		testGrant(),
	)
	if err != nil {
		t.Fatalf("baseline Collect() error = %v, want nil", err)
	}
	baseHint := baseRes.Generation.FreshnessHint
	assertContentDigestFreshnessHint(t, baseHint)

	cases := []struct {
		name   string
		mutate func(*CollectionResult)
	}{
		{
			name: "dashboard title changed",
			mutate: func(snap *CollectionResult) {
				snap.Resources[1].Title = "Checkout overview v2"
			},
		},
		{
			name: "dashboard updated_at changed",
			mutate: func(snap *CollectionResult) {
				snap.Resources[1].UpdatedAt = snap.Resources[1].UpdatedAt.Add(time.Minute)
			},
		},
		{
			name: "dashboard added",
			mutate: func(snap *CollectionResult) {
				snap.Resources = append(snap.Resources, Resource{
					Class: ResourceClassDashboard,
					ID:    99,
					UID:   "dashboard-uid-2",
					Title: "Billing overview",
				})
			},
		},
		{
			name: "alert rule title changed",
			mutate: func(snap *CollectionResult) {
				snap.Rules[0].Title = "Critical error rate"
			},
		},
		{
			name: "alert rule updated_at changed",
			mutate: func(snap *CollectionResult) {
				snap.Rules[0].UpdatedAt = snap.Rules[0].UpdatedAt.Add(time.Minute)
			},
		},
		{
			name: "alert rule added",
			mutate: func(snap *CollectionResult) {
				snap.Rules = append(snap.Rules, AlertRule{
					UID:   "alert-rule-uid-3",
					Title: "Saturation warning",
				})
			},
		},
		{
			name: "partial read status changed",
			mutate: func(snap *CollectionResult) {
				snap.Stats.Partial = true
				snap.Warnings = append(snap.Warnings, Warning{
					ResourceClass: ResourceClassAlertRule,
					Reason:        WarningRateLimited,
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mutated := richSnapshot(observedAt)
			tc.mutate(&mutated)
			got, err := testSource(t, stubClient{result: mutated}).Collect(
				context.Background(),
				testClaim(),
				testGrant(),
			)
			if err != nil {
				t.Fatalf("mutated Collect() error = %v, want nil", err)
			}
			assertContentDigestFreshnessHint(t, got.Generation.FreshnessHint)
			if got.Generation.FreshnessHint == baseHint {
				t.Fatalf("FreshnessHint did not change after %s: still %q", tc.name, got.Generation.FreshnessHint)
			}
		})
	}
}

func TestContentFreshnessHintEdgeCases(t *testing.T) {
	t.Parallel()

	emptyHint, err := contentFreshnessHint(nil)
	if err != nil {
		t.Fatalf("contentFreshnessHint(nil) error = %v, want nil", err)
	}
	assertContentDigestFreshnessHint(t, emptyHint)

	// Nil payload and empty/volatile-only payload serialize identically.
	f1 := collector.Fact{
		Kind:          KindObservedDashboard,
		SchemaVersion: SchemaVersionV1,
		StableKey:     "custom-key",
		Payload:       nil,
	}
	f2 := collector.Fact{
		Kind:          KindObservedDashboard,
		SchemaVersion: SchemaVersionV1,
		StableKey:     "custom-key",
		SourceRef:     collector.SourceRef{GenerationID: "gen-2"},
		Payload: map[string]any{
			"generation_id": "gen-2",
			"observed_at":   "2026-05-16T11:00:00Z",
		},
	}
	h1, err := contentFreshnessHint([]collector.Fact{f1})
	if err != nil {
		t.Fatalf("contentFreshnessHint(f1) error = %v", err)
	}
	h2, err := contentFreshnessHint([]collector.Fact{f2})
	if err != nil {
		t.Fatalf("contentFreshnessHint(f2) error = %v", err)
	}
	if h1 != h2 {
		t.Fatalf("nil payload hint %q != volatile-only payload hint %q", h1, h2)
	}

	// Tombstone and payload tie-breaking sort deterministically regardless of order.
	live := collector.Fact{
		Kind:      KindObservedDashboard,
		StableKey: "k1",
		Payload:   map[string]any{"a": "1"},
	}
	liveB := collector.Fact{
		Kind:      KindObservedDashboard,
		StableKey: "k1",
		Payload:   map[string]any{"a": "2"},
	}
	tomb := collector.Fact{
		Kind:      KindObservedDashboard,
		StableKey: "k1",
		Tombstone: true,
		Payload:   map[string]any{"a": "1"},
	}
	ha, err := contentFreshnessHint([]collector.Fact{tomb, liveB, live})
	if err != nil {
		t.Fatalf("contentFreshnessHint(order A) error = %v", err)
	}
	hb, err := contentFreshnessHint([]collector.Fact{live, tomb, liveB})
	if err != nil {
		t.Fatalf("contentFreshnessHint(order B) error = %v", err)
	}
	if ha != hb {
		t.Fatalf("order A hint %q != order B hint %q", ha, hb)
	}
	liveOnly, err := contentFreshnessHint([]collector.Fact{live})
	if err != nil {
		t.Fatalf("contentFreshnessHint(live) error = %v", err)
	}
	tombOnly, err := contentFreshnessHint([]collector.Fact{tomb})
	if err != nil {
		t.Fatalf("contentFreshnessHint(tomb) error = %v", err)
	}
	if liveOnly == tombOnly {
		t.Fatalf("tombstone flag did not change digest: %q", liveOnly)
	}

	// Unmarshalable payload returns an error rather than silently hashing junk.
	bad := collector.Fact{
		Kind:    KindObservedDashboard,
		Payload: map[string]any{"bad": func() {}},
	}
	if _, err := contentFreshnessHint([]collector.Fact{bad}); err == nil {
		t.Fatal("contentFreshnessHint(unmarshalable) = nil error, want error")
	}
}
