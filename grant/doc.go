// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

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
