// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package grant enforces the core-issued producer grant at the emission
// edge of the extracted Grafana collector.
//
// The grant is issued by core under docs/public/reference/
// component-producer-grants.md (#6709) and installed at cutover under the
// #4047 gate. The draft terms live in producer-grant.manifest.DRAFT.yaml
// in eshu-hq/eshu (go/cmd/collector-grafana, #8857): producer
// dev.eshu.collector.grafana, version 0.1.2, scope grafana, authority mode
// (draft terms as issued at 0.1.2; the enforced version is Version below)
// core_issued_grant, covering the four observed kinds at schema 1.0.0 with
// a 720h maximum lifetime when issuance is known (the host registry records
// no issuance time, so delivered grants are held to a future expiry only).
//
// STUB: Check verifies grant shape, producer identity, version, scope,
// kind coverage, schema versions, and expiry only. It does NOT verify a
// core issuance signature — no signature scheme exists yet, and issuance
// itself is core-owned. The host request carries no grant, so Check guards
// only a delivered-but-wrong one; an absent grant proceeds under host-side
// admission.
package grant

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// ProducerID is the first-party producer identity from the grant draft.
	ProducerID = "dev.eshu.collector.grafana"
	// Version is the draft producer version. It must match
	// metadata.version at admission.
	Version = "0.1.7"
	// Scope must match the manifest-declared collector kind at admission.
	Scope = "grafana"
	// SchemaVersionV1 is the schema version every covered kind carries.
	SchemaVersionV1 = "1.0.0"
	// MaxLifetime bounds grant duration: no non-expiring grants.
	MaxLifetime = 720 * time.Hour
)

// coveredKinds lists the core-owned fact kinds this producer may emit
// after cutover. Declared Grafana evidence stays core/GitOps-owned and is
// NOT covered: the extracted collector must never emit declared kinds.
// Unexported so no importer can shrink or widen coverage and still pass
// Check; read a copy through CoveredKinds.
var coveredKinds = []string{
	"observability.source_instance",
	"observability.observed_dashboard",
	"observability.observed_rule",
	"observability.contact_point",
	"observability.active_alert",
	"observability.coverage_warning",
}

// CoveredKinds returns a copy of the covered kind set. The copy defends
// the fail-closed claim: mutating the returned slice cannot change what
// Check enforces.
func CoveredKinds() []string {
	out := make([]string, len(coveredKinds))
	copy(out, coveredKinds)
	return out
}

// ErrDenied is the fail-closed denial returned when no usable core-issued
// grant is present. Every Check failure wraps it.
var ErrDenied = errors.New("grafana producer grant denied")

// KindGrant covers one core-owned fact kind at explicit schema versions.
type KindGrant struct {
	Kind           string
	SchemaVersions []string
}

// Grant is a core-issued producer grant under check at every emission when
// one is delivered (the host itself delivers none).
type Grant struct {
	ProducerID string
	Version    string
	Scope      string
	Kinds      []KindGrant
	IssuedAt   time.Time
	ExpiresAt  time.Time
}

// IsZero reports whether no grant was delivered at all. The extension host
// request carries no grant field, so a live claim always arrives with a
// zero Grant and host-side admission (the registry "producer grant allowed"
// decision) is the operative gate; Collect skips Check in that case. A
// partially populated grant is NOT zero and still fails closed.
func (g Grant) IsZero() bool {
	return strings.TrimSpace(g.ProducerID) == "" &&
		strings.TrimSpace(g.Version) == "" &&
		strings.TrimSpace(g.Scope) == "" &&
		len(g.Kinds) == 0 &&
		g.IssuedAt.IsZero() &&
		g.ExpiresAt.IsZero()
}

// Check enforces the grant draft at the emission edge and fails closed on
// any mismatch. A zero now falls back to the current time.
//
// Issuance enforcement is conditional: the host grant registry records
// expires_at but no issued_at, so a delivered grant with zero IssuedAt skips
// the future-issuance and lifetime-cap checks (they cannot be evaluated) and
// is still held to a future ExpiresAt. When IssuedAt is present it is fully
// enforced, so the MaxLifetime cap stays meaningful for complete records.
func Check(g Grant, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if strings.TrimSpace(g.ProducerID) == "" {
		return fmt.Errorf("%w: no grant installed", ErrDenied)
	}
	if g.ProducerID != ProducerID {
		return fmt.Errorf("%w: producer %q is not %q", ErrDenied, g.ProducerID, ProducerID)
	}
	if g.Version != Version {
		return fmt.Errorf("%w: version %q does not match %q", ErrDenied, g.Version, Version)
	}
	if g.Scope != Scope {
		return fmt.Errorf("%w: scope %q does not match %q", ErrDenied, g.Scope, Scope)
	}
	if err := checkCoverage(g.Kinds); err != nil {
		return err
	}
	if g.ExpiresAt.IsZero() || !g.ExpiresAt.After(now) {
		return fmt.Errorf("%w: grant is expired or has no expiry", ErrDenied)
	}
	if !g.IssuedAt.IsZero() {
		if g.IssuedAt.After(now) {
			return fmt.Errorf("%w: grant issued in the future", ErrDenied)
		}
		lifetime := g.ExpiresAt.Sub(g.IssuedAt)
		if lifetime <= 0 {
			return fmt.Errorf("%w: grant lifetime must be positive", ErrDenied)
		}
		if lifetime > MaxLifetime {
			return fmt.Errorf("%w: grant lifetime %s exceeds %s", ErrDenied, lifetime, MaxLifetime)
		}
	}
	return nil
}

// checkCoverage requires exactly the draft kind set, each at schema 1.0.0.
// Extra kinds are denied: after cutover this producer owns only live
// observed evidence, never declared kinds.
func checkCoverage(kinds []KindGrant) error {
	if len(kinds) != len(coveredKinds) {
		return fmt.Errorf("%w: grant covers %d kinds, want %d", ErrDenied, len(kinds), len(coveredKinds))
	}
	covered := make(map[string]string, len(kinds))
	for _, kind := range kinds {
		covered[kind.Kind] = strings.Join(kind.SchemaVersions, ",")
	}
	for _, want := range coveredKinds {
		versions, ok := covered[want]
		if !ok {
			return fmt.Errorf("%w: grant does not cover kind %q", ErrDenied, want)
		}
		if versions != SchemaVersionV1 {
			return fmt.Errorf("%w: kind %q covers schemas %q, want %q", ErrDenied, want, versions, SchemaVersionV1)
		}
	}
	return nil
}
