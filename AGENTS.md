<!-- SPDX-License-Identifier: MIT -->
<!-- Copyright (c) 2026 eshu-hq -->

# Agent rules for eshu-collector-grafana

Repo-specific rules for automated contributors. Human-facing docs start at
`README.md`; package contracts live in each `doc.go`.

## Scope and boundaries

- This is a standalone satellite collector. Import only the published SDK
  modules under `github.com/eshu-hq/eshu-sdk/` (`collector`, `factschema`,
  `otel`, `runtimecontract`), `go.opentelemetry.io/otel`, `gopkg.in/yaml.v3`,
  the standard library, and this module. `boundary_test.go` enforces it:
  no Eshu core imports, no cross-collector imports, no cgo.
- `go.mod` must never carry a `replace` directive. Pin released proxy
  versions only.
- Admission, scheduling, storage, and retry policy are host-owned. This
  repo reads Grafana (GET only), builds facts, and returns one result.

## Wire and telemetry invariants

- Stdout is exactly one JSON `collector.Result` (plus the optional
  top-level `cursor` object). All logs go to stderr as canonical JSON via
  the `BootstrapCollector` logger; never write diagnostics to stdout.
- Metrics use the manifest prefix `eshu_dp_grafana_` and are relayed in
  `Result.Telemetry`; keep `manifest.yaml`, `collector.MetricsPrefix`, and
  `grafana.MetricsPrefix` in sync.
- Spans are `grafana.observe` and `grafana.fetch` with closed-set bounded
  attributes only. Series labels go through `grafana.BoundedProvider`,
  `grafana.BoundedStatusClass`, and `grafana.BoundedFactKind`; span
  attributes and log fields go through `collector.BoundedResultState` and
  `collector.BoundedFailureClass`. `grafana.BoundedLabelValue` is reserved
  only for non-closed charset guarding, never for closed-set series labels
  or span attributes.
- No token, base URL, provider body, or cursor value may reach a fact,
  metric label, span attribute, log field, or error string. Keep the
  redaction and canary tests green without weakening assertions.

## Change discipline

- Every `.go` file carries the MIT SPDX header and stays at or under
  500 lines; split files instead of growing past the cap.
- Every non-test Go package keeps a `doc.go`.
- Never lower `COVERAGE_FLOOR` in `Makefile` or `.github/workflows/ci.yml`,
  and never weaken conformance, boundary, cursor, or redaction tests to
  make a change pass.
- `manifest.yaml` `metadata.version` and `grant.Version` move together;
  emitted fact kinds must stay covered by `grant.CoveredKinds()`.
- Write tests first for behavior changes, then run `make ci` (lint, test,
  race plus coverage floor) before pushing.
- Branch from `main`; never push to `main`. Commits and docs carry no
  attribution trailers and no internal tracker references, hostnames, or
  credentials.
