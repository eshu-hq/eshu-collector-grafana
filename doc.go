// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Package collector packages the Grafana collector entrypoint, the embedded
// component manifest, and the delivered-grant check path.
//
// With no arguments (or --sdk-stdio) the cmd/collector binary serves one
// claim: it reads one collector-sdk/v1alpha1 request from stdin — claim and
// activation config — drives one grafana.ClaimedSource collection, and
// writes one result to stdout. This collector keeps no grant registry of its
// own: the host request carries no grant, so host-side admission is the
// operative gate and grant.Check guards only a delivered-but-wrong grant.
//
// The host may inject durable cursor state as config.host_scope_cursor
// (eshu-hq/eshu#13386). Handler.HandleWithCursor compares the content digest
// of a clean collection (including complete scans carrying only informational
// stale or manual_provider_resource warnings, which are covered by
// contentFreshnessHint) with that cursor and, when the digest, config
// fingerprint, digest version, and 24-hour age cap all agree, returns an
// unchanged result with zero facts. On any committed partial, truncated, or
// degraded collection (API/coverage-loss warnings, partial or failure
// statuses, unrecognized or unrepresented warnings, or no usable digest), it
// advances the cursor to CursorUnconfirmedSentinel ("grafana-unconfirmed") so
// a later clean recovery cannot falsely match an older digest and return
// unchanged. Retryable and terminal results never emit a cursor, logging
// ignored_invalid on stderr only when an injected host_scope_cursor was
// malformed.
//
// The claim-driven source lives in the grafana package and the grant edge
// in the grant package; this package adapts the host wire to those two
// seams.
package collector
