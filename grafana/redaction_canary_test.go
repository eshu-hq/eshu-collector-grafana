// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRedactionCanaryZeroSecretLeakageAcrossAllFactKinds(t *testing.T) {
	t.Parallel()

	canaries := []string{
		"CANARY-DS-BASIC-PASS-9911",
		"CANARY-DS-SECURE-JSON-9912",
		"CANARY-DS-URL-CREDS-9913",
		"CANARY-DS-URL-QUERY-9914",
		"CANARY-DASH-QUERY-BEARER-9915",
		"CANARY-DASH-URL-TOKEN-9916",
		"CANARY-RULE-CONTACT-9917",
		"CANARY-RULE-WEBHOOK-9918",
		"CANARY-RULE-RUNBOOK-TOKEN-9919",
		"CANARY-CP-PD-INTEGRATION-KEY-9920",
		"CANARY-CP-ROUTING-KEY-9921",
		"CANARY-CP-SLACK-WEBHOOK-9922",
		"CANARY-CP-SLACK-TOKEN-9923",
		"CANARY-CP-WEBHOOK-BEARER-9924",
		"CANARY-CP-WEBHOOK-PASS-9925",
		"CANARY-CP-PRIVATE-EMAIL-9926@corp.example",
		"CANARY-CP-PHONE-9927",
		"CANARY-ALERT-GEN-CREDS-9928",
		"CANARY-ALERT-GEN-TOKEN-9929",
		"CANARY-ALERT-SECRET-ANNOTATION-9930",
		"CANARY-POLICY-SECRET-VAL-9931",
		"CANARY-GRAFANA-API-TOKEN-9932",
	}

	fixedNow := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			writeJSON(t, w, []map[string]any{
				{
					"id":        1,
					"uid":       "dash-canary",
					"type":      "dash-db",
					"title":     "Canary Dashboard",
					"folderUid": "folder-1",
					"url":       "/d/dash-canary?token=CANARY-DASH-URL-TOKEN-9916",
				},
			})
		case "/api/dashboards/uid/dash-canary":
			writeJSON(t, w, map[string]any{
				"meta": map[string]any{
					"updated": "2026-07-01T17:00:00Z",
				},
				"dashboard": map[string]any{
					"uid":   "dash-canary",
					"title": "Canary Dashboard",
					"panels": []map[string]any{
						{
							"id":         1,
							"type":       "timeseries",
							"datasource": map[string]any{"type": "prometheus", "uid": "ds-canary"},
							"targets": []map[string]any{
								{
									"expr": `rate(api_requests_total{service="billing"}[5m]) # Authorization: Bearer CANARY-DASH-QUERY-BEARER-9915`,
								},
							},
						},
					},
				},
			})
		case "/api/datasources":
			writeJSON(t, w, []map[string]any{
				{
					"id":                1,
					"uid":               "ds-canary",
					"name":              "Canary Prom",
					"type":              "prometheus",
					"url":               "https://svc:CANARY-DS-URL-CREDS-9913@prom.internal:9090/prom?api_key=CANARY-DS-URL-QUERY-9914",
					"access":            "proxy",
					"isDefault":         true,
					"basicAuth":         true,
					"basicAuthPassword": "CANARY-DS-BASIC-PASS-9911",
					"secureJsonData":    map[string]any{"httpHeaderValue1": "CANARY-DS-SECURE-JSON-9912"},
				},
			})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{
				{
					"uid":             "rule-canary",
					"title":           "Canary Alert Rule",
					"ruleGroup":       "canary-group",
					"folderUID":       "folder-1",
					"condition":       "A",
					"for":             "1m",
					"noDataState":     "OK",
					"execErrState":    "Error",
					"updated":         "2026-07-01T17:30:00Z",
					"contactPoint":    "CANARY-RULE-CONTACT-9917",
					"notification":    "https://hooks.example.test/CANARY-RULE-WEBHOOK-9918",
					"notificationUrl": "https://hooks.example.test/CANARY-RULE-WEBHOOK-9918",
					"labels": map[string]any{
						"service":   "billing",
						"api_token": "CANARY-RULE-CONTACT-9917",
					},
					"annotations": map[string]any{
						"summary":     "Billing latency high",
						"runbook_url": "https://runbooks.example.test/billing?token=CANARY-RULE-RUNBOOK-TOKEN-9919",
						"secret_note": "CANARY-ALERT-SECRET-ANNOTATION-9930",
					},
					"data": []map[string]any{
						{
							"refId":         "A",
							"datasourceUid": "ds-canary",
							"model": map[string]any{
								"expr": `up{service="billing"} == 0`,
							},
						},
					},
				},
			})
		case "/api/v1/provisioning/contact-points":
			writeJSON(t, w, []map[string]any{
				{
					"uid":  "cp-pd",
					"name": "pagerduty-canary",
					"type": "pagerduty",
					"settings": map[string]any{
						"service":        "billing-service",
						"integrationKey": "CANARY-CP-PD-INTEGRATION-KEY-9920",
						"routing_key":    "CANARY-CP-ROUTING-KEY-9921",
					},
				},
				{
					"uid":  "cp-slack",
					"name": "slack-canary",
					"type": "slack",
					"settings": map[string]any{
						"recipient": "#billing-alerts",
						"url":       "https://hooks.slack.com/services/T1/B1/CANARY-CP-SLACK-WEBHOOK-9922",
						"token":     "CANARY-CP-SLACK-TOKEN-9923",
					},
				},
				{
					"uid":  "cp-webhook",
					"name": "webhook-canary",
					"type": "webhook",
					"settings": map[string]any{
						"url":                       "https://hooks.example.test/v1?secret=CANARY-CP-WEBHOOK-BEARER-9924",
						"authorization_credentials": "CANARY-CP-WEBHOOK-BEARER-9924",
						"password":                  "CANARY-CP-WEBHOOK-PASS-9925",
					},
				},
				{
					"uid":  "cp-email",
					"name": "email-canary",
					"type": "email",
					"settings": map[string]any{
						"addresses": "CANARY-CP-PRIVATE-EMAIL-9926@corp.example",
						"phone":     "CANARY-CP-PHONE-9927",
					},
				},
			})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{
				"receiver": "pagerduty-canary",
				"routes": []map[string]any{
					{
						"receiver": "slack-canary",
						"object_matchers": [][]string{
							{"service", "=", "billing"},
							{"routing_key", "=", "CANARY-POLICY-SECRET-VAL-9931"},
						},
					},
				},
			})
		case "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{
				{
					"fingerprint":  "alert-fp-canary",
					"startsAt":     "2026-07-01T17:45:00Z",
					"updatedAt":    "2026-07-01T17:55:00Z",
					"generatorURL": "https://user:CANARY-ALERT-GEN-CREDS-9928@grafana.example.test/alerting/grafana/rule-canary/view?token=CANARY-ALERT-GEN-TOKEN-9929",
					"status":       map[string]any{"state": "active"},
					"labels": map[string]any{
						"__alert_rule_uid__": "rule-canary",
						"alertname":          "Canary Alert Rule",
						"service":            "billing",
						"severity":           "critical",
					},
					"annotations": map[string]any{
						"summary":     "Billing latency high",
						"secret_note": "CANARY-ALERT-SECRET-ANNOTATION-9930",
					},
				},
			})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-grafana",
		Now:                 func() time.Time { return fixedNow },
		Targets: []TargetConfig{{
			ScopeID:    "grafana:prod",
			InstanceID: "grafana-prod",
			BaseURL:    server.URL,
			Token:      "CANARY-GRAFANA-API-TOKEN-9932",
			Enabled:    true,
		}},
		ClientFactory: func(target TargetConfig) (EvidenceClient, error) {
			return NewHTTPClient(HTTPClientConfig{
				BaseURL: target.BaseURL,
				Token:   target.Token,
				Client:  server.Client(),
				Now:     func() time.Time { return fixedNow },
			})
		},
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}

	g := testGrant()
	g.IssuedAt = fixedNow.Add(-time.Hour)
	g.ExpiresAt = fixedNow.Add(24 * time.Hour)
	res, err := source.Collect(context.Background(), testClaim(), g)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if len(res.Facts) < 6 {
		t.Fatalf("len(res.Facts) = %d, want >= 6 emitted facts across all kinds", len(res.Facts))
	}

	wireJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("json.Marshal(result) error = %v", err)
	}
	rendered := string(wireJSON)

	// Positive controls: plaintext structural metadata MUST be present so the
	// negative canary checks below are meaningful.
	for _, positive := range []string{
		"Canary Dashboard",
		"Canary Prom",
		"Canary Alert Rule",
		"billing-service",
		"#billing-alerts",
		"alert-fp-canary",
	} {
		if !strings.Contains(rendered, positive) {
			t.Fatalf("positive control %q missing from emitted wire JSON", positive)
		}
	}

	// Negative canary assertions: ZERO secrets may appear anywhere in wire JSON.
	for _, canary := range canaries {
		if strings.Contains(rendered, canary) {
			t.Errorf("REDACTION BREACH: canary %q leaked into emitted wire JSON", canary)
		}
	}
}

func TestRedactionTruncationPreservesValidUTF8(t *testing.T) {
	t.Parallel()

	longQuery := strings.Repeat("a", maxQueryLength-1) + "😀"
	if got := sanitizeQuery(longQuery); !utf8.ValidString(got) || len(got) > maxQueryLength {
		t.Fatalf("sanitizeQuery() invalid UTF-8 or over limit: valid=%v len=%d", utf8.ValidString(got), len(got))
	}

	longAnnotation := strings.Repeat("b", maxAnnotationLength-1) + "é"
	if got := sanitizeAnnotationText(longAnnotation, maxAnnotationLength); !utf8.ValidString(got) || len(got) > maxAnnotationLength {
		t.Fatalf("sanitizeAnnotationText() invalid UTF-8 or over limit: valid=%v len=%d", utf8.ValidString(got), len(got))
	}

	longTarget := strings.Repeat("c", maxValueLength-1) + "🔥"
	if got := sanitizeTargetIdentifier(longTarget); !utf8.ValidString(got) || len(got) > maxValueLength {
		t.Fatalf("sanitizeTargetIdentifier() invalid UTF-8 or over limit: valid=%v len=%d", utf8.ValidString(got), len(got))
	}
}
