// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"encoding/json"
	"testing"
)

// Golden vectors cut from the in-tree constructors
// (go/internal/collector/observability/grafana in eshu-hq/eshu,
// extractionPrepContext/Resource/Rule + Warning{Dashboard, RateLimited}),
// extended for eshu-collector-grafana#38 plaintext structural fields
// (factschema/v0.1.0-rc.21) while preserving all legacy stable keys and
// title/URL fingerprints byte-identically.
const (
	goldenStableKeySourceInstance = "observability.source_instance:grafana:generation-9:4c1e93a919e505519d55701e88978920c726c505e4a6ba515d074d80a0b723a9"
	goldenStableKeyDashboard      = "observability.observed_dashboard:grafana:generation-9:4660a8f348b294dd01005ff4ba59feb9a555ede54b433d7ccebff2f77a59132c"
	goldenStableKeyRule           = "observability.observed_rule:grafana:generation-9:eee635bc6f183a11e0181d37c4fb9ca9cf6ef10139abb881e321c7b0b546b745"
	goldenStableKeyWarning        = "observability.coverage_warning:grafana:generation-9:e24820af56d17a15a091416c55fdcebfc3194abf00e4c8ab9f59a0503cb7c196"

	goldenTitleFingerprint = "sha256:41b87cc3c00fad40685e1cb80f6e9ccb628c1d2fbce0d74e6c4879ed9785debe"
)

const goldenDashboardPayload = `{"collector_instance_id":"collector-grafana","datasource_type":"prometheus","declared_match_state":"not_compared","folder_uid":"folder-uid-1","freshness_state":"current","generation_id":"grafana:generation-9","observed_at":"2026-05-16T11:00:00Z","outcome":"observed","provenance":{"provider":"grafana","scope_id":"grafana:prod","source_instance_id":"prod"},"provider":"grafana","provider_object_uid":"dashboard-uid-1","redaction_state":"applied","redaction_version":"observability-live-grafana-v1","resource_class":"dashboard","sanitized_url":"https://grafana.example.test/d/dashboard-uid-1","scope_id":"grafana:prod","source_class":"observed","source_instance_id":"prod","source_kind":"grafana","title":"Checkout overview","title_fingerprint":"sha256:41b87cc3c00fad40685e1cb80f6e9ccb628c1d2fbce0d74e6c4879ed9785debe","title_present":true,"updated_at":"2026-05-16T10:00:00Z","url_fingerprint":"sha256:764fc085391fc7e6282970d15de0d06ad73a69a305845d3215ffa2dd3c5c68f3","url_present":true,"url_redacted":true}`

func TestExtractionPrepGoldenVectors(t *testing.T) {
	t.Parallel()

	facts := extractionPrepFacts(t, extractionPrepContext())
	if len(facts) != 4 {
		t.Fatalf("len(facts) = %d, want 4", len(facts))
	}
	wantKeys := []string{
		goldenStableKeySourceInstance,
		goldenStableKeyDashboard,
		goldenStableKeyRule,
		goldenStableKeyWarning,
	}
	for i, want := range wantKeys {
		if facts[i].StableKey != want {
			t.Errorf("fact[%d] StableKey = %q, want in-tree golden %q", i, facts[i].StableKey, want)
		}
	}
	if got := fingerprint("Checkout overview"); got != goldenTitleFingerprint {
		t.Errorf("fingerprint(title) = %q, want in-tree golden %q", got, goldenTitleFingerprint)
	}
	payloadBytes, err := json.Marshal(facts[1].Payload)
	if err != nil {
		t.Fatalf("json.Marshal(dashboard payload) error = %v", err)
	}
	if string(payloadBytes) != goldenDashboardPayload {
		t.Errorf("dashboard payload bytes differ from in-tree golden:\n got: %s\nwant: %s", string(payloadBytes), goldenDashboardPayload)
	}
}

func TestContactPointAndActiveAlertGoldenDeterminism(t *testing.T) {
	t.Parallel()

	ctx := extractionPrepContext()
	isDefault := true
	cpFact1, err := NewContactPointEnvelope(ctx, ContactPoint{
		UID:              "cp-pd-1",
		Name:             "payments-pagerduty",
		IntegrationType:  "pagerduty",
		TargetIdentifier: "payments-api",
		RouteMatchers:    map[string]string{"service": "checkout"},
		IsDefault:        &isDefault,
		Redacted:         true,
	})
	if err != nil {
		t.Fatalf("NewContactPointEnvelope() error = %v", err)
	}
	cpFact2, err := NewContactPointEnvelope(ctx, ContactPoint{
		UID:              "cp-pd-1",
		Name:             "payments-pagerduty",
		IntegrationType:  "pagerduty",
		TargetIdentifier: "payments-api",
		RouteMatchers:    map[string]string{"service": "checkout"},
		IsDefault:        &isDefault,
		Redacted:         true,
	})
	if err != nil {
		t.Fatalf("NewContactPointEnvelope() second error = %v", err)
	}
	if cpFact1.StableKey != cpFact2.StableKey {
		t.Fatalf("contact point StableKey not deterministic: %q vs %q", cpFact1.StableKey, cpFact2.StableKey)
	}
	cpRaw1, _ := json.Marshal(cpFact1.Payload)
	cpRaw2, _ := json.Marshal(cpFact2.Payload)
	if string(cpRaw1) != string(cpRaw2) {
		t.Fatalf("contact point payload not deterministic:\n%s\nvs\n%s", cpRaw1, cpRaw2)
	}

	alertFact1, err := NewActiveAlertEnvelope(ctx, ActiveAlert{
		UID:                   "fp-1",
		Fingerprint:           "fp-1",
		RuleUID:               "alert-rule-uid-1",
		RuleName:              "High error rate",
		State:                 "firing",
		Severity:              "critical",
		Labels:                map[string]string{"service": "checkout", "severity": "critical"},
		Annotations:           map[string]string{"summary": "Error rate above 1%"},
		SanitizedGeneratorURL: "https://grafana.example.test/alerting/grafana/alert-rule-uid-1/view",
	})
	if err != nil {
		t.Fatalf("NewActiveAlertEnvelope() error = %v", err)
	}
	alertFact2, err := NewActiveAlertEnvelope(ctx, ActiveAlert{
		UID:                   "fp-1",
		Fingerprint:           "fp-1",
		RuleUID:               "alert-rule-uid-1",
		RuleName:              "High error rate",
		State:                 "firing",
		Severity:              "critical",
		Labels:                map[string]string{"service": "checkout", "severity": "critical"},
		Annotations:           map[string]string{"summary": "Error rate above 1%"},
		SanitizedGeneratorURL: "https://grafana.example.test/alerting/grafana/alert-rule-uid-1/view",
	})
	if err != nil {
		t.Fatalf("NewActiveAlertEnvelope() second error = %v", err)
	}
	if alertFact1.StableKey != alertFact2.StableKey {
		t.Fatalf("active alert StableKey not deterministic: %q vs %q", alertFact1.StableKey, alertFact2.StableKey)
	}
	alertRaw1, _ := json.Marshal(alertFact1.Payload)
	alertRaw2, _ := json.Marshal(alertFact2.Payload)
	if string(alertRaw1) != string(alertRaw2) {
		t.Fatalf("active alert payload not deterministic:\n%s\nvs\n%s", alertRaw1, alertRaw2)
	}
}
