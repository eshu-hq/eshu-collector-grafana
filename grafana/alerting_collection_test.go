// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
)

func TestHTTPClientCollectsContactPointsPoliciesAlertsAndExpandedRules(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 7, 1, 16, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			writeJSON(t, w, []map[string]any{
				{"id": 1, "uid": "folder-ops", "type": "dash-folder", "title": "Operations", "updated": "2026-07-01T10:00:00Z"},
			})
		case "/api/datasources":
			writeJSON(t, w, []map[string]any{
				{"uid": "prom-main", "name": "Prom Main", "type": "prometheus"},
				{"uid": "prom-backup", "name": "Prom Backup", "type": "prometheus"},
			})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{
				{
					"uid":          "rule-high-err",
					"title":        "High Error Rate",
					"ruleGroup":    "checkout-slo",
					"folderUID":    "folder-ops",
					"condition":    "C",
					"for":          "5m",
					"noDataState":  "NoData",
					"execErrState": "Alerting",
					"updated":      "2026-07-01T15:00:00Z",
					"labels": map[string]any{
						"severity":  "critical",
						"service":   "checkout",
						"namespace": "prod",
					},
					"annotations": map[string]any{
						"summary":     "Checkout 5xx rate above 1%",
						"runbook_url": "https://runbooks.example.test/checkout-5xx?token=strip-me",
					},
					"data": []map[string]any{
						{
							"refId":         "A",
							"datasourceUid": "prom-main",
							"model": map[string]any{
								"expr": `sum(rate(http_requests_total{namespace="prod",service="checkout",status=~"5.."}[5m]))`,
							},
						},
						{
							"refId":         "B",
							"datasourceUid": "prom-backup",
							"model": map[string]any{
								"expr": `sum(rate(http_requests_total{namespace="prod",service="checkout"}[5m]))`,
							},
						},
						{
							"refId":         "C",
							"datasourceUid": "__expr__",
							"model":         map[string]any{"type": "math", "expression": "$A / $B > 0.01"},
						},
					},
				},
			})
		case "/api/v1/provisioning/contact-points":
			writeJSON(t, w, []map[string]any{
				{
					"uid":                   "cp-pd-1",
					"name":                  "payments-pagerduty",
					"type":                  "pagerduty",
					"disableResolveMessage": false,
					"settings": map[string]any{
						"service":        "payments-api",
						"integrationKey": "SECRET-PD-KEY",
					},
				},
				{
					"uid":                   "cp-slack-1",
					"name":                  "sre-slack",
					"type":                  "slack",
					"disableResolveMessage": true,
					"settings": map[string]any{
						"recipient": "#sre-alerts",
						"url":       "https://hooks.slack.com/services/T1/B1/SECRET",
					},
				},
			})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{
				"receiver": "sre-slack",
				"group_by": []string{"grafana_folder", "alertname"},
				"routes": []map[string]any{
					{
						"receiver": "payments-pagerduty",
						"object_matchers": [][]string{
							{"service", "=", "checkout"},
							{"severity", "=~", "critical|high"},
						},
						"group_by": []string{"service", "alertname"},
						"continue": true,
					},
				},
			})
		case "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{
				{
					"fingerprint":  "fp-alert-1",
					"startsAt":     "2026-07-01T15:50:00Z",
					"updatedAt":    "2026-07-01T15:59:00Z",
					"generatorURL": "https://user:pass@grafana.example.test/alerting/grafana/rule-high-err/view?orgId=1&token=secret",
					"status":       map[string]any{"state": "active"},
					"labels": map[string]any{
						"__alert_rule_uid__": "rule-high-err",
						"alertname":          "High Error Rate",
						"grafana_folder":     "Operations",
						"severity":           "critical",
						"service":            "checkout",
						"namespace":          "prod",
					},
					"annotations": map[string]any{
						"summary":     "Checkout 5xx rate above 1%",
						"runbook_url": "https://runbooks.example.test/checkout-5xx?token=strip-me",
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
			Token:      "grafana-token",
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
	if _, err := collector.NewValidator(grantContract()).ValidateResult(res); err != nil {
		t.Fatalf("ValidateResult() error = %v, want validator-clean output", err)
	}

	var (
		gotRule  bool
		gotPD    bool
		gotSlack bool
		gotAlert bool
	)
	for _, fact := range res.Facts {
		env := toFactschemaEnvelope(t, fact)
		switch fact.Kind {
		case KindObservedRule:
			decoded, err := factschema.DecodeObservabilityObservedRule(env)
			if err != nil {
				t.Fatalf("DecodeObservabilityObservedRule() error = %v", err)
			}
			gotRule = true
			if decoded.Title == nil || *decoded.Title != "High Error Rate" {
				t.Errorf("rule Title = %v, want High Error Rate", decoded.Title)
			}
			if decoded.FolderTitle == nil || *decoded.FolderTitle != "Operations" {
				t.Errorf("rule FolderTitle = %v, want Operations", decoded.FolderTitle)
			}
			if decoded.Condition == nil || *decoded.Condition != "C" {
				t.Errorf("rule Condition = %v, want C", decoded.Condition)
			}
			if decoded.For == nil || *decoded.For != "5m" {
				t.Errorf("rule For = %v, want 5m", decoded.For)
			}
			if decoded.NoDataState == nil || *decoded.NoDataState != "NoData" {
				t.Errorf("rule NoDataState = %v, want NoData", decoded.NoDataState)
			}
			if decoded.ExecErrState == nil || *decoded.ExecErrState != "Alerting" {
				t.Errorf("rule ExecErrState = %v, want Alerting", decoded.ExecErrState)
			}
			if decoded.Expression == nil || *decoded.Expression == "" {
				t.Errorf("rule Expression is empty")
			}
			if want := []string{"prom-backup", "prom-main"}; !reflect.DeepEqual(decoded.DatasourceUIDs, want) {
				t.Errorf("rule DatasourceUIDs = %v, want %v", decoded.DatasourceUIDs, want)
			}
			if decoded.Labels["severity"] != "critical" || decoded.Labels["service"] != "checkout" {
				t.Errorf("rule Labels = %v", decoded.Labels)
			}
			if decoded.Annotations["runbook_url"] != "https://runbooks.example.test/checkout-5xx" {
				t.Errorf("rule Annotations[runbook_url] = %q, want sanitized", decoded.Annotations["runbook_url"])
			}
			if decoded.ActiveAlertCount == nil || *decoded.ActiveAlertCount != 1 {
				t.Errorf("rule ActiveAlertCount = %v, want 1", decoded.ActiveAlertCount)
			}
		case KindContactPoint:
			decoded, err := factschema.DecodeObservabilityContactPoint(env)
			if err != nil {
				t.Fatalf("DecodeObservabilityContactPoint() error = %v", err)
			}
			switch decoded.ContactPointUID {
			case "cp-pd-1":
				gotPD = true
				if decoded.Name == nil || *decoded.Name != "payments-pagerduty" {
					t.Errorf("pd Name = %v", decoded.Name)
				}
				if decoded.IntegrationType == nil || *decoded.IntegrationType != "pagerduty" {
					t.Errorf("pd IntegrationType = %v", decoded.IntegrationType)
				}
				if decoded.TargetIdentifier == nil || *decoded.TargetIdentifier != "payments-api" {
					t.Errorf("pd TargetIdentifier = %v, want payments-api", decoded.TargetIdentifier)
				}
				if decoded.RouteMatchers["service"] != "checkout" {
					t.Errorf("pd RouteMatchers = %v", decoded.RouteMatchers)
				}
				if len(decoded.Routes) != 1 || len(decoded.Routes[0].Matchers) != 2 {
					t.Errorf("pd Routes = %#v, want 1 route with 2 matchers", decoded.Routes)
				}
				if decoded.IsDefault == nil || *decoded.IsDefault {
					t.Errorf("pd IsDefault = %v, want false", decoded.IsDefault)
				}
			case "cp-slack-1":
				gotSlack = true
				if decoded.TargetIdentifier == nil || *decoded.TargetIdentifier != "#sre-alerts" {
					t.Errorf("slack TargetIdentifier = %v, want #sre-alerts", decoded.TargetIdentifier)
				}
				if decoded.IsDefault == nil || !*decoded.IsDefault {
					t.Errorf("slack IsDefault = %v, want true", decoded.IsDefault)
				}
				if decoded.DisableResolveMessage == nil || !*decoded.DisableResolveMessage {
					t.Errorf("slack DisableResolveMessage = %v, want true", decoded.DisableResolveMessage)
				}
			}
		case KindActiveAlert:
			decoded, err := factschema.DecodeObservabilityActiveAlert(env)
			if err != nil {
				t.Fatalf("DecodeObservabilityActiveAlert() error = %v", err)
			}
			gotAlert = true
			if decoded.AlertUID != "fp-alert-1" {
				t.Errorf("alert AlertUID = %q, want fp-alert-1", decoded.AlertUID)
			}
			if decoded.RuleUID == nil || *decoded.RuleUID != "rule-high-err" {
				t.Errorf("alert RuleUID = %v, want rule-high-err", decoded.RuleUID)
			}
			if decoded.RuleName == nil || *decoded.RuleName != "High Error Rate" {
				t.Errorf("alert RuleName = %v, want High Error Rate", decoded.RuleName)
			}
			if decoded.State == nil || *decoded.State != "firing" {
				t.Errorf("alert State = %v, want firing", decoded.State)
			}
			if decoded.Severity == nil || *decoded.Severity != "critical" {
				t.Errorf("alert Severity = %v, want critical", decoded.Severity)
			}
			if decoded.SanitizedGeneratorURL == nil || *decoded.SanitizedGeneratorURL != "https://grafana.example.test/alerting/grafana/rule-high-err/view" {
				t.Errorf("alert SanitizedGeneratorURL = %v", decoded.SanitizedGeneratorURL)
			}
			if decoded.Annotations["runbook_url"] != "https://runbooks.example.test/checkout-5xx" {
				t.Errorf("alert Annotations[runbook_url] = %q", decoded.Annotations["runbook_url"])
			}
		}
	}
	if !gotRule || !gotPD || !gotSlack || !gotAlert {
		t.Fatalf("missing expected facts: rule=%v pd=%v slack=%v alert=%v", gotRule, gotPD, gotSlack, gotAlert)
	}
}

func TestHTTPClientPaginationStopsEarlyAndAllowsLimitBeyond500AndFlagsMaxPages(t *testing.T) {
	t.Parallel()

	t.Run("stops early once limit exceeded", func(t *testing.T) {
		t.Parallel()
		searchPages := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/search":
				searchPages++
				writeJSON(t, w, []map[string]any{
					{"id": searchPages*2 - 1, "uid": fmt.Sprintf("folder-%d-a", searchPages), "type": "dash-folder", "title": "F", "updated": "2026-07-01T00:00:00Z"},
					{"id": searchPages * 2, "uid": fmt.Sprintf("folder-%d-b", searchPages), "type": "dash-folder", "title": "F", "updated": "2026-07-01T00:00:00Z"},
				})
			case "/api/datasources", "/api/v1/provisioning/alert-rules", "/api/v1/provisioning/contact-points", "/api/alertmanager/grafana/api/v2/alerts":
				writeJSON(t, w, []map[string]any{})
			case "/api/v1/provisioning/policies":
				writeJSON(t, w, map[string]any{})
			default:
				t.Fatalf("unexpected path %q", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "tok", Client: server.Client()})
		if err != nil {
			t.Fatalf("NewHTTPClient() error = %v", err)
		}
		res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
			Provider:      ProviderGrafana,
			ScopeID:       "grafana:prod",
			InstanceID:    "prod",
			BaseURL:       server.URL,
			Token:         "tok",
			ResourceLimit: 2,
		})
		if err != nil {
			t.Fatalf("CollectObservedMetadata() error = %v", err)
		}
		if searchPages != 2 {
			t.Fatalf("searchPages = %d, want 2 (must stop immediately once limit is exceeded instead of fetching all maxSearchPages)", searchPages)
		}
		if !res.Stats.Truncated {
			t.Fatal("Stats.Truncated = false, want true")
		}
		assertWarningReason(t, res.Warnings, WarningTruncated)
	})

	t.Run("emits WarningTruncated when maxSearchPages exhausted", func(t *testing.T) {
		t.Parallel()
		searchPages := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/search":
				searchPages++
				items := make([]map[string]any, 0, maxSearchPageSize)
				for i := range maxSearchPageSize {
					items = append(items, map[string]any{
						"id":      searchPages*1000 + i,
						"uid":     fmt.Sprintf("f-%d-%d", searchPages, i),
						"type":    "dash-folder",
						"title":   "F",
						"updated": "2026-07-01T00:00:00Z",
					})
				}
				writeJSON(t, w, items)
			case "/api/datasources", "/api/v1/provisioning/alert-rules", "/api/v1/provisioning/contact-points", "/api/alertmanager/grafana/api/v2/alerts":
				writeJSON(t, w, []map[string]any{})
			case "/api/v1/provisioning/policies":
				writeJSON(t, w, map[string]any{})
			default:
				t.Fatalf("unexpected path %q", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "tok", Client: server.Client()})
		if err != nil {
			t.Fatalf("NewHTTPClient() error = %v", err)
		}
		res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
			Provider:       ProviderGrafana,
			ScopeID:        "grafana:prod",
			InstanceID:     "prod",
			BaseURL:        server.URL,
			Token:          "tok",
			ResourceLimit:  1500,
			MaxSearchPages: 2,
		})
		if err != nil {
			t.Fatalf("CollectObservedMetadata() error = %v", err)
		}
		if searchPages != 2 {
			t.Fatalf("searchPages = %d, want 2", searchPages)
		}
		if len(res.Resources) != 1000 {
			t.Fatalf("len(Resources) = %d, want 1000 (2 full pages of 500)", len(res.Resources))
		}
		if !res.Stats.Truncated {
			t.Fatal("Stats.Truncated = false, want true when maxSearchPages exhausted")
		}
		assertWarningReason(t, res.Warnings, WarningTruncated)
	})

	t.Run("accepts configurable resource_limit beyond 500", func(t *testing.T) {
		t.Parallel()
		source, err := NewClaimedSource(SourceConfig{
			CollectorInstanceID: "collector-grafana",
			Targets: []TargetConfig{{
				ScopeID:       "grafana:large",
				InstanceID:    "large",
				BaseURL:       "https://grafana.example.test",
				Token:         "tok",
				ResourceLimit: 1200,
				Enabled:       true,
			}},
			ClientFactory: func(TargetConfig) (EvidenceClient, error) { return stubClient{}, nil },
		})
		if err != nil {
			t.Fatalf("NewClaimedSource(resource_limit=1200) error = %v, want nil", err)
		}
		if source.targets["grafana:large"].config.ResourceLimit != 1200 {
			t.Fatalf("ResourceLimit = %d, want 1200", source.targets["grafana:large"].config.ResourceLimit)
		}
	})
}
