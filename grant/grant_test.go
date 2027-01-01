// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grant

import (
	"errors"
	"testing"
	"time"
)

func validTestGrant() Grant {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	return Grant{
		ProducerID: ProducerID,
		Version:    Version,
		Scope:      Scope,
		Kinds: []KindGrant{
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

func TestCheckAcceptsDraftShapedGrant(t *testing.T) {
	t.Parallel()

	if Version != "0.2.1" {
		t.Fatalf("Version = %q, want 0.2.1", Version)
	}
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	if err := Check(validTestGrant(), now); err != nil {
		t.Fatalf("Check(valid) error = %v, want nil", err)
	}
}

// TestCheckAcceptsHostShapedGrant pins the live-ops-qa regression: the host
// grant registry records expires_at but no issued_at, so a delivered grant
// with zero IssuedAt and a future expiry must pass (issuance checks are
// skipped, not failed). A grant that is expired must still deny.
func TestCheckAcceptsHostShapedGrant(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 16, 11, 10, 0, 0, time.UTC)
	delivered := validTestGrant()
	delivered.IssuedAt = time.Time{}
	delivered.ExpiresAt = now.Add(720 * time.Hour)
	if err := Check(delivered, now); err != nil {
		t.Fatalf("Check(host-shaped, no issued_at) error = %v, want nil", err)
	}
	delivered.ExpiresAt = now.Add(-time.Second)
	if err := Check(delivered, now); err == nil {
		t.Fatal("Check(host-shaped, expired) = nil, want fail-closed denial")
	}
}

func TestCheckFailsClosed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	valid := validTestGrant()

	tests := []struct {
		name   string
		mutate func(*Grant)
	}{
		{"zero grant denies", func(g *Grant) { *g = Grant{} }},
		{"wrong producer denies", func(g *Grant) { g.ProducerID = "dev.eshu.collector.other" }},
		{"wrong version denies", func(g *Grant) { g.Version = "9.9.9" }},
		{"wrong scope denies", func(g *Grant) { g.Scope = "prometheus" }},
		{"missing kind denies", func(g *Grant) { g.Kinds = g.Kinds[:len(g.Kinds)-1] }},
		{"extra kind denies", func(g *Grant) {
			g.Kinds = append(g.Kinds, KindGrant{Kind: "observability.declared_dashboard", SchemaVersions: []string{"1.0.0"}})
		}},
		{"wrong schema denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{"2.0.0"} }},
		{"expired denies", func(g *Grant) { g.ExpiresAt = now.Add(-time.Second) }},
		{"missing expiry denies", func(g *Grant) { g.ExpiresAt = time.Time{} }},
		{"non-positive lifetime denies", func(g *Grant) { g.ExpiresAt = g.IssuedAt }},
		{"overlong lifetime denies", func(g *Grant) { g.ExpiresAt = g.IssuedAt.Add(721 * time.Hour) }},
		{"future-issued denies", func(g *Grant) { g.IssuedAt = now.Add(time.Hour) }},
		{"blank producer denies", func(g *Grant) { g.ProducerID = "" }},
		{"whitespace-only producer denies", func(g *Grant) { g.ProducerID = "   " }},
		{"padded producer denies", func(g *Grant) { g.ProducerID = " " + ProducerID + " " }},
		{"producer case mismatch denies", func(g *Grant) { g.ProducerID = "Dev.Eshu.Collector.Grafana" }},
		{"blank version denies", func(g *Grant) { g.Version = "" }},
		{"whitespace-only version denies", func(g *Grant) { g.Version = " " }},
		{"padded version denies", func(g *Grant) { g.Version = Version + " " }},
		{"blank scope denies", func(g *Grant) { g.Scope = "" }},
		{"whitespace-only scope denies", func(g *Grant) { g.Scope = "\t" }},
		{"padded scope denies", func(g *Grant) { g.Scope = " " + Scope }},
		{"scope case mismatch denies", func(g *Grant) { g.Scope = "Grafana" }},
		{"nil kinds denies", func(g *Grant) { g.Kinds = nil }},
		{"empty kinds denies", func(g *Grant) { g.Kinds = []KindGrant{} }},
		{"duplicate kind denies", func(g *Grant) { g.Kinds[5] = g.Kinds[0] }},
		{"declared kind replacing a covered kind denies", func(g *Grant) {
			g.Kinds[5] = KindGrant{Kind: "observability.declared_dashboard", SchemaVersions: []string{"1.0.0"}}
		}},
		{"unknown kind replacing a covered kind denies", func(g *Grant) {
			g.Kinds[0] = KindGrant{Kind: "observability.unknown", SchemaVersions: []string{"1.0.0"}}
		}},
		{"blank kind denies", func(g *Grant) { g.Kinds[2].Kind = "" }},
		{"whitespace kind denies", func(g *Grant) { g.Kinds[2].Kind = "  " }},
		{"padded kind denies", func(g *Grant) { g.Kinds[2].Kind = " " + g.Kinds[2].Kind }},
		{"kind case mismatch denies", func(g *Grant) { g.Kinds[2].Kind = "Observability.Observed_Rule" }},
		{"nil schema versions denies", func(g *Grant) { g.Kinds[1].SchemaVersions = nil }},
		{"empty schema versions denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{} }},
		{"blank schema version denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{""} }},
		{"extra schema version denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{"1.0.0", "2.0.0"} }},
		{"duplicate schema version denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{"1.0.0", "1.0.0"} }},
		{"padded schema version denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{" 1.0.0"} }},
		{"joined schema versions in one string denies", func(g *Grant) { g.Kinds[1].SchemaVersions = []string{"1.0.0,1.0.0"} }},
		{"expiry exactly at now denies", func(g *Grant) { g.ExpiresAt = now }},
		{"expiry at issuance denies", func(g *Grant) { g.IssuedAt = now.Add(-time.Hour); g.ExpiresAt = g.IssuedAt }},
		{"expiry before issuance denies", func(g *Grant) { g.IssuedAt = now.Add(2 * time.Hour); g.ExpiresAt = now.Add(time.Hour) }},
		{"lifetime one nanosecond over the cap denies", func(g *Grant) { g.ExpiresAt = g.IssuedAt.Add(MaxLifetime + time.Nanosecond) }},
		{"issued one nanosecond in the future denies", func(g *Grant) { g.IssuedAt = now.Add(time.Nanosecond); g.ExpiresAt = g.IssuedAt.Add(time.Hour) }},
		{"host-shaped grant without expiry denies", func(g *Grant) { g.IssuedAt = time.Time{}; g.ExpiresAt = time.Time{} }},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			candidate := valid
			// Deep-copy the kind slice so mutations stay case-local.
			candidate.Kinds = append([]KindGrant(nil), valid.Kinds...)
			tt.mutate(&candidate)
			err := Check(candidate, now)
			if err == nil {
				t.Errorf("Check() = nil, want fail-closed denial for %s", tt.name)
			} else if !errors.Is(err, ErrDenied) {
				t.Errorf("Check() error = %v, want it to wrap ErrDenied for %s", err, tt.name)
			}
		})
	}
}

func TestCoveredKindsCopyCannotWeakenCheck(t *testing.T) {
	t.Parallel()

	mutated := CoveredKinds()
	mutated[0] = "observability.declared_dashboard"
	mutated = append(mutated, "observability.extra_kind")
	if len(mutated) != len(coveredKinds)+1 {
		t.Fatalf("len(mutated copy) = %d, want %d", len(mutated), len(coveredKinds)+1)
	}

	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	if err := Check(validTestGrant(), now); err != nil {
		t.Fatalf("Check(valid) after mutating the CoveredKinds() copy = %v, want nil (copy must not affect enforcement)", err)
	}
	if got := CoveredKinds(); got[0] != "observability.source_instance" || len(got) != 6 {
		t.Fatalf("CoveredKinds() = %q, want the intact 6-kind set", got)
	}
}

func TestGrantIsZero(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	if !(Grant{}).IsZero() {
		t.Fatal("zero Grant.IsZero() = false, want true")
	}
	// Only the exactly zero grant means "none delivered", so it is the only
	// shape Collect may skip Check for. Every partial grant below —
	// including whitespace-only fields and a present but empty Kinds slice —
	// is a delivered-but-malformed grant: it must not read as zero, and
	// Check must deny it.
	partials := map[string]Grant{
		"producer only":          {ProducerID: ProducerID},
		"whitespace producer":    {ProducerID: "   "},
		"version only":           {Version: Version},
		"whitespace version":     {Version: " "},
		"scope only":             {Scope: Scope},
		"whitespace scope":       {Scope: "\n"},
		"empty kinds slice":      {Kinds: []KindGrant{}},
		"zero kind entry":        {Kinds: []KindGrant{{}}},
		"issued_at only":         {IssuedAt: now},
		"expires_at only":        {ExpiresAt: now.Add(time.Hour)},
		"valid grant":            validTestGrant(),
		"expiry without version": {ProducerID: ProducerID, Scope: Scope, ExpiresAt: now.Add(time.Hour)},
	}
	for name, partial := range partials {
		if partial.IsZero() {
			t.Errorf("%s: IsZero() = true, want false (a partial grant must reach Check)", name)
			continue
		}
		if name == "valid grant" {
			continue
		}
		if err := Check(partial, now); !errors.Is(err, ErrDenied) {
			t.Errorf("%s: Check(partial) = %v, want a denial wrapping ErrDenied", name, err)
		}
	}
}

// TestCheckAcceptsBoundaryGrants pins the inclusive edges of the time and
// coverage rules so hardening cannot silently tighten legitimate grants:
// issuance exactly at now, expiry one nanosecond after now, a lifetime of
// exactly MaxLifetime, and coverage delivered in any order all pass.
func TestCheckAcceptsBoundaryGrants(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)

	edge := validTestGrant()
	edge.IssuedAt = now
	edge.ExpiresAt = now.Add(time.Nanosecond)
	if err := Check(edge, now); err != nil {
		t.Errorf("Check(issued at now, expires 1ns later) = %v, want nil", err)
	}

	maxed := validTestGrant()
	maxed.ExpiresAt = now.Add(time.Nanosecond)
	maxed.IssuedAt = maxed.ExpiresAt.Add(-MaxLifetime)
	if err := Check(maxed, now); err != nil {
		t.Errorf("Check(lifetime exactly MaxLifetime) = %v, want nil", err)
	}

	reordered := validTestGrant()
	for i, j := 0, len(reordered.Kinds)-1; i < j; i, j = i+1, j-1 {
		reordered.Kinds[i], reordered.Kinds[j] = reordered.Kinds[j], reordered.Kinds[i]
	}
	if err := Check(reordered, now); err != nil {
		t.Errorf("Check(kinds in reverse order) = %v, want nil (coverage is a set)", err)
	}
}

// TestCheckZeroNowUsesWallClock pins the documented fallback: a zero now
// evaluates the grant against the current time rather than the zero time,
// under which every expiry would look future-dated.
func TestCheckZeroNowUsesWallClock(t *testing.T) {
	t.Parallel()

	live := validTestGrant()
	live.IssuedAt = time.Now().UTC().Add(-time.Hour)
	live.ExpiresAt = time.Now().UTC().Add(time.Hour)
	if err := Check(live, time.Time{}); err != nil {
		t.Errorf("Check(live grant, zero now) = %v, want nil", err)
	}
	live.ExpiresAt = time.Now().UTC().Add(-time.Hour)
	if err := Check(live, time.Time{}); !errors.Is(err, ErrDenied) {
		t.Errorf("Check(expired grant, zero now) = %v, want a denial wrapping ErrDenied", err)
	}
}

// TestCheckDoesNotMutateGrant proves enforcement is read-only: checking a
// grant must not reorder its kinds or rewrite its schema versions, because
// callers may reuse the same delivered record across claims.
func TestCheckDoesNotMutateGrant(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	candidate := validTestGrant()
	before := append([]KindGrant(nil), candidate.Kinds...)
	if err := Check(candidate, now); err != nil {
		t.Fatalf("Check(valid) = %v, want nil", err)
	}
	for i := range before {
		if candidate.Kinds[i].Kind != before[i].Kind ||
			len(candidate.Kinds[i].SchemaVersions) != 1 ||
			candidate.Kinds[i].SchemaVersions[0] != before[i].SchemaVersions[0] {
			t.Fatalf("Check mutated the grant: kinds[%d] = %+v, want %+v", i, candidate.Kinds[i], before[i])
		}
	}
}
