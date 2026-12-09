// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package grafana collects bounded live Grafana metadata as observability
// source facts for the collector-sdk/v1alpha1 wire contract.
//
// The package reads configured Grafana API targets and emits
// observability.source_instance, observability.observed_dashboard,
// observability.observed_rule, observability.contact_point,
// observability.active_alert, and observability.coverage_warning facts.
// Structural metadata (titles, names, folder references, tags, sanitized URLs,
// panel datasource/metric/label references, contact point routing metadata, and
// active alerts) is emitted alongside legacy fingerprints while strictly
// redacting datasource credentials, secureJsonData, webhook secrets, routing
// keys, tokens, passwords, auth headers, and private contact emails or phones.
// Core owns admission,
// projection, persistence, claim mutation, fencing, and declared/applied/
// observed comparison: this package returns a collector.Result per host
// claim and enforces a delivered core-issued producer grant (see the grant
// package) at every emission; an absent grant proceeds under host-side
// admission.
//
// Extracted from eshu-hq/eshu go/internal/collector/observability/grafana
// (#8857). Contract payloads merge through the pinned
// github.com/eshu-hq/eshu-sdk/factschema module; HTTP transport and failure
// classification come from the pinned
// github.com/eshu-hq/eshu-sdk/collector/transport package.
package grafana
