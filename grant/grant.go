// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package grant enforces the core-issued producer grant at the emission
// edge of the Grafana collector.
//
// Trust boundary: admission is a core host decision, not a collector one.
// The host owns grant issuance, its producer-grant registry (including
// revocation), and the "producer grant allowed" decision that admits a
// claim before this collector ever runs. Core defines no issuance
// signature scheme for producer grants — no authority key and no signing
// envelope exists in the core or SDK contract — so there is no signature
// for a collector to verify, and this package deliberately invents no
// collector-local signing protocol that core could not issue against. If
// core ever defines signed issuance, verification belongs in that shared
// contract first; until then the host that delivers the claim is the
// authority, and this package is the fail-closed second gate behind it.
//
// What this package does enforce, on any grant that is delivered, is the
// exact grant core issues for dev.eshu.collector.grafana: producer
// identity, Version, scope "grafana", exactly the six covered observed
// fact kinds (no missing, duplicate, unknown, or declared kinds), each at
// exactly schema 1.0.0, a non-zero expiry still in the future, and — when
// issuance is recorded — issuance not in the future with a lifetime of at
// most MaxLifetime. The host registry records no issuance time, so a
// host-shaped grant (zero IssuedAt) is held to the future expiry only; its
// lifetime bound stays a host-side issuance property this edge cannot
// recompute.
//
// The host request carries no grant field, so an exactly zero Grant means
// "host already admitted this claim" and collection proceeds under that
// admission. Any non-zero grant is delivered input and must pass Check in
// full: partially populated, blank, or whitespace-padded grants fail
// closed rather than slipping through as absent.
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
// decision) is the operative gate; Collect skips Check in that case.
//
// The comparison is exact, never trimmed: a whitespace-only field or a
// present but empty Kinds slice is a delivered-but-malformed grant, not an
// absent one. Treating either as zero would let it bypass Check entirely,
// so every partially populated grant reports non-zero here and then fails
// closed in Check.
func (g Grant) IsZero() bool {
	return g.ProducerID == "" &&
		g.Version == "" &&
		g.Scope == "" &&
		g.Kinds == nil &&
		g.IssuedAt.IsZero() &&
		g.ExpiresAt.IsZero()
}

// Check enforces a delivered grant at the emission edge and fails closed,
// wrapping ErrDenied, on any mismatch: blank or padded fields, a producer,
// version, or scope other than the exact constants, coverage other than
// the exact covered kind set at schema 1.0.0, a missing or elapsed expiry,
// future issuance, or a non-positive or overlong lifetime. Check is
// read-only and never mutates the grant. A zero now falls back to the
// current time. Callers gate on IsZero first: Check itself also denies the
// zero grant, so no call order can turn an absent grant into a pass here.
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

// checkCoverage requires exactly the covered kind set, each at exactly
// schema 1.0.0. The set is matched exactly, never trimmed or joined: a
// blank, padded, duplicate, unknown, or declared kind is denied by name
// rather than only surfacing as some other kind missing, and a schema list
// holding anything other than the single string "1.0.0" — duplicates,
// extras, blanks, or several versions packed into one string — is denied.
// Extra and declared kinds are denied because this producer owns only live
// observed evidence, never declared kinds.
func checkCoverage(kinds []KindGrant) error {
	if len(kinds) != len(coveredKinds) {
		return fmt.Errorf("%w: grant covers %d kinds, want %d", ErrDenied, len(kinds), len(coveredKinds))
	}
	allowed := make(map[string]struct{}, len(coveredKinds))
	for _, want := range coveredKinds {
		allowed[want] = struct{}{}
	}
	seen := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		if _, ok := allowed[kind.Kind]; !ok {
			return fmt.Errorf("%w: grant covers unknown kind %q", ErrDenied, kind.Kind)
		}
		if _, dup := seen[kind.Kind]; dup {
			return fmt.Errorf("%w: grant covers kind %q more than once", ErrDenied, kind.Kind)
		}
		seen[kind.Kind] = struct{}{}
		if len(kind.SchemaVersions) != 1 || kind.SchemaVersions[0] != SchemaVersionV1 {
			return fmt.Errorf(
				"%w: kind %q covers schemas %q, want exactly %q",
				ErrDenied, kind.Kind, strings.Join(kind.SchemaVersions, ","), SchemaVersionV1,
			)
		}
	}
	// Exactly len(coveredKinds) entries, each allowed and none repeated,
	// can only be the full covered set: a missing kind would have to be
	// displaced by a duplicate or an unknown kind, both denied above.
	return nil
}
