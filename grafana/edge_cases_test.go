// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func TestQueryExtractionAndSanitizationEdgeCases(t *testing.T) {
	t.Parallel()

	catalog := newDatasourceCatalog([]Resource{
		{Class: ResourceClassDashboard, UID: "dash-ignored"},
		{Class: ResourceClassDatasource, UID: "prom-uid", Name: "Prom Main", DatasourceType: "prometheus"},
	})
	panels := []dashboardPanel{
		{
			Type:       "timeseries",
			Datasource: "Prom Main",
			Targets: []map[string]any{
				{
					"datasource": map[string]any{"uid": "unknown-ds", "type": "loki"},
					"expr":       `sum by (le, service) (rate(http_requests_total{namespace="prod",service!="health",service=~"api|.*|checkout",job='worker',app=` + "`web`" + `,deployment="v1"}[5m])) + $interval + ${window} + 42.5`,
				},
				{
					"datasource": "-- Mixed --",
					"query":      `metric_alpha / metric_beta # comment with secret=hidden` + "\n" + `+ metric_gamma`,
				},
				{
					"datasource": "$ds_var",
					"expr":       `secret_query{namespace="prod"} token=LEAKED`,
				},
			},
		},
		{
			Type:       "stat",
			Datasource: map[string]any{"uid": "-- Grafana --", "type": "grafana"},
			Targets: []map[string]any{
				{"expr": `unclosed_metric{namespace="prod", broken`},
			},
		},
	}

	got := extractDashboardDetails(panels, catalog)
	if got.PanelCount != 2 {
		t.Errorf("PanelCount = %d, want 2", got.PanelCount)
	}
	if want := []string{"prom-uid", "unknown-ds"}; !reflect.DeepEqual(got.DatasourceUIDs, want) {
		t.Errorf("DatasourceUIDs = %v, want %v", got.DatasourceUIDs, want)
	}
	if want := []string{"Prom Main"}; !reflect.DeepEqual(got.DatasourceNames, want) {
		t.Errorf("DatasourceNames = %v, want %v", got.DatasourceNames, want)
	}
	if want := []string{"loki", "prometheus"}; !reflect.DeepEqual(got.DatasourceTypes, want) {
		t.Errorf("DatasourceTypes = %v, want %v", got.DatasourceTypes, want)
	}
	for _, wantMetric := range []string{"http_requests_total", "metric_alpha", "metric_beta", "metric_gamma"} {
		found := false
		for _, m := range got.ReferencedMetrics {
			if m == wantMetric {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("ReferencedMetrics %v missing %q", got.ReferencedMetrics, wantMetric)
		}
	}
	for _, q := range got.ReferencedQueries {
		if strings.Contains(q, "LEAKED") || strings.Contains(q, "secret=hidden") {
			t.Errorf("ReferencedQueries leaked secret: %q", q)
		}
	}

	// Sanitization helpers edge cases.
	if out := sanitizeURL("file:///etc/passwd"); out != "" {
		t.Errorf("sanitizeURL(file) = %q, want empty", out)
	}
	if out := sanitizeURL("://bad-url"); out != "" {
		t.Errorf("sanitizeURL(invalid) = %q, want empty", out)
	}
	if out := sanitizeURL(""); out != "" {
		t.Errorf("sanitizeURL(empty) = %q, want empty", out)
	}
	if out := sanitizeURL("user:pass@grafana.test/d/abc"); out != "" {
		t.Errorf("sanitizeURL(opaque userinfo) = %q, want empty", out)
	}
	if out := sanitizeURL("//user:pass@grafana.test/d/abc"); out != "" {
		t.Errorf("sanitizeURL(protocol-relative userinfo) = %q, want empty", out)
	}
	base, _ := url.Parse("https://user:pass@grafana.test/root?x=1#f")
	if out := sanitizeURLWithBase("/d/abc?token=1#top", base); out != "https://grafana.test/d/abc" {
		t.Errorf("sanitizeURLWithBase() = %q, want https://grafana.test/d/abc", out)
	}
	if out := sanitizeQuery(strings.Repeat("a", maxQueryLength+50)); len(out) != maxQueryLength {
		t.Errorf("len(long sanitizeQuery) = %d, want %d", len(out), maxQueryLength)
	}
	if out := sanitizeQuery(`metric{a="escaped \" quote"} # trailing`); out != `metric{a="escaped \" quote"}` {
		t.Errorf("sanitizeQuery(escaped quote) = %q", out)
	}
	if out := sanitizeAnnotationText("see https://u:p@docs.test/run?k=1 for details", 512); out != "see https://docs.test/run for details" {
		t.Errorf("sanitizeAnnotationText(url) = %q", out)
	}
	if out := sanitizeAnnotationText("contact alice@example.com", 512); out != "" {
		t.Errorf("sanitizeAnnotationText(email) = %q, want empty", out)
	}
	if out := sanitizeAnnotationText(strings.Repeat("x", 40), 10); len(out) != 10 {
		t.Errorf("len(truncated sanitizeAnnotationText) = %d, want 10", len(out))
	}
	if out := sanitizeTargetIdentifier("https://hooks.example.test/secret"); out != "" {
		t.Errorf("sanitizeTargetIdentifier(url) = %q, want empty", out)
	}
	if out := sanitizeTargetIdentifier("alice@example.com"); out != "" {
		t.Errorf("sanitizeTargetIdentifier(email) = %q, want empty", out)
	}
	if out := sanitizeTargetIdentifier("Bearer abc123"); out != "" {
		t.Errorf("sanitizeTargetIdentifier(bearer) = %q, want empty", out)
	}
	if out := sanitizeTargetIdentifier(strings.Repeat("z", maxValueLength+20)); len(out) != maxValueLength {
		t.Errorf("len(long sanitizeTargetIdentifier) = %d, want %d", len(out), maxValueLength)
	}
	if got := sanitizeRouteMatchers(map[string]string{"": "x", "api_key": "val", "service": "a@b.com", "env": "prod"}); !reflect.DeepEqual(got, map[string]string{"env": "prod"}) {
		t.Errorf("sanitizeRouteMatchers() = %v", got)
	}
	if got := sanitizeNotificationRoutes([]observabilityv1.NotificationRoute{
		{Matchers: []string{"token=secret"}},
		{Matchers: []string{"service=api"}, GroupBy: []string{"service"}},
	}); len(got) != 1 {
		t.Errorf("sanitizeNotificationRoutes() = %#v, want 1 clean route", got)
	}
	if isSensitiveKey("") || !isSensitiveKey("integrationKey") || isSensitiveKey("service") {
		t.Error("isSensitiveKey classification mismatch")
	}
	if !containsSecretText("https://u:p@host.test/x") || containsSecretText("plain-value") {
		t.Error("containsSecretText classification mismatch")
	}
	if got := filterAllowlistedLabels(map[string]string{"service": "alice@example.com", "unknown": "x", "": "y"}); got != nil {
		t.Errorf("filterAllowlistedLabels(all filtered) = %v, want nil", got)
	}
	if got := filterAllowlistedAnnotations(map[string]string{"dashboard_url": "https://grafana.test/d/1?token=x", "other": "drop"}); got["dashboard_url"] != "https://grafana.test/d/1" || len(got) != 1 {
		t.Errorf("filterAllowlistedAnnotations() = %v", got)
	}
}

func TestAlertingPoliciesStatesTruncationAndFallbacks(t *testing.T) {
	t.Parallel()

	// Verify all alert state normalizations, opsgenie contact target, legacy policy matchers, and fallbackAlertUID.
	for in, want := range map[string]string{
		"active":      "firing",
		"firing":      "firing",
		"unprocessed": "pending",
		"pending":     "pending",
		"suppressed":  "suppressed",
		"silenced":    "suppressed",
		"inhibited":   "suppressed",
		"alerting":    "alerting",
		"custom":      "custom",
	} {
		if got := normalizeAlertState(in); got != want {
			t.Errorf("normalizeAlertState(%q) = %q, want %q", in, got, want)
		}
	}

	targetID, redacted := extractSafeContactTarget("opsgenie", map[string]any{"team": "platform-oncall", "apiKey": "secret"})
	if targetID != "platform-oncall" || !redacted {
		t.Errorf("opsgenie target=%q redacted=%v, want platform-oncall true", targetID, redacted)
	}
	if id, red := extractSafeContactTarget("slack", nil); id != "" || red {
		t.Errorf("nil settings target=%q red=%v", id, red)
	}
	if got := ruleUIDFromGeneratorURL("https://grafana.test/alerting/grafana/rule-42/view?orgId=1"); got != "rule-42" {
		t.Errorf("ruleUIDFromGeneratorURL() = %q, want rule-42", got)
	}
	if got := ruleUIDFromGeneratorURL("https://grafana.test/other"); got != "" {
		t.Errorf("ruleUIDFromGeneratorURL(other) = %q, want empty", got)
	}
	if got := fallbackAlertUID("rule-1", "HighErr", map[string]string{"service": "api"}); !strings.HasPrefix(got, "sha256:") {
		t.Errorf("fallbackAlertUID() = %q, want sha256", got)
	}
	if got := fallbackAlertUID("", "", nil); got != "" {
		t.Errorf("fallbackAlertUID(empty) = %q, want empty", got)
	}

	// Legacy match/match_re/matchers + nested routes.
	cps := []ContactPoint{
		{UID: "cp-1", Name: "root-cp"},
		{UID: "cp-2", Name: "child-cp"},
	}
	cont := false
	policy := notificationPolicyNode{
		Receiver: "root-cp",
		Routes: []notificationPolicyNode{
			{
				Receiver: "child-cp",
				Matchers: []string{"severity=warning", "token=secret"},
				Match:    map[string]string{"env": "prod"},
				MatchRE:  map[string]string{"service": "pay.*"},
				Continue: &cont,
			},
		},
	}
	applyNotificationPolicies(&policy, cps)
	if len(cps[1].Routes) != 1 || len(cps[1].Routes[0].Matchers) != 3 {
		t.Fatalf("child routes = %#v, want 1 route with 3 matchers", cps[1].Routes)
	}
	if cps[1].RouteMatchers["env"] != "prod" || cps[1].RouteMatchers["severity"] != "warning" {
		t.Fatalf("child RouteMatchers = %v", cps[1].RouteMatchers)
	}

	// Contact points + active alerts truncation and stale folders/dashboards.
	fixedNow := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			writeJSON(t, w, []map[string]any{
				{"id": 1, "uid": "f-stale", "type": "dash-folder", "title": "Old Folder"},
				{"id": 2, "uid": "d-stale", "type": "dash-db", "title": "", "folderUid": "f-stale"},
			})
		case "/api/folders/f-stale":
			writeJSON(t, w, map[string]any{
				"uid":     "f-stale",
				"title":   "Old Folder",
				"url":     "/dashboards/f/f-stale",
				"updated": "2026-07-01T00:00:00Z",
			})
		case "/api/dashboards/uid/d-stale":
			writeJSON(t, w, map[string]any{
				"meta": map[string]any{
					"created": "2026-07-01T00:00:00Z",
					"url":     "/d/d-stale",
				},
				"dashboard": map[string]any{
					"uid":    "d-stale",
					"title":  "Old Dashboard",
					"panels": []map[string]any{},
				},
			})
		case "/api/datasources", "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/contact-points":
			writeJSON(t, w, []map[string]any{
				{"uid": "cp-1", "name": "cp-1", "type": "slack"},
				{"uid": "cp-2", "name": "cp-2", "type": "slack"},
				{"uid": "cp-3", "name": "cp-3", "type": "slack"},
			})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{"receiver": "cp-1"})
		case "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{
				{"generatorURL": "https://grafana.test/alerting/grafana/r-1/view", "status": map[string]any{"state": "active"}, "labels": map[string]any{"alertname": "A1"}},
				{"fingerprint": "fp-2", "status": map[string]any{"state": "pending"}, "labels": map[string]any{"alertname": "A2"}},
				{"fingerprint": "fp-3", "status": map[string]any{"state": "suppressed"}, "labels": map[string]any{"alertname": "A3"}},
			})
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Token:   "tok",
		Client:  server.Client(),
		Now:     func() time.Time { return fixedNow },
	})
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
		StaleAfter:    24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if len(res.ContactPoints) != 2 || len(res.ActiveAlerts) != 2 || !res.Stats.Truncated {
		t.Fatalf("truncation mismatch: cps=%d alerts=%d truncated=%v", len(res.ContactPoints), len(res.ActiveAlerts), res.Stats.Truncated)
	}
	assertWarningReason(t, res.Warnings, WarningStale)
	assertWarningReason(t, res.Warnings, WarningTruncated)
}

func TestHTTPClientEndpointErrorsAndValidationLimits(t *testing.T) {
	t.Parallel()

	// Exercise grafanaOperationForEndpoint for every endpoint + default.
	ops := map[string]string{
		searchEndpoint:                "search_resources",
		datasourcesEndpoint:           "list_datasources",
		alertRulesEndpoint:            "list_alert_rules",
		contactPointsEndpoint:         "list_contact_points",
		policiesEndpoint:              "get_notification_policies",
		activeAlertsEndpoint:          "list_active_alerts",
		dashboardDetailPrefix + "abc": "get_dashboard",
		folderDetailPrefix + "fld":    "get_folder",
		"/api/unknown":                "",
	}
	for ep, want := range ops {
		if got := grafanaOperationForEndpoint(ep); got != want {
			t.Errorf("grafanaOperationForEndpoint(%q) = %q, want %q", ep, got, want)
		}
	}

	// Normalization clamp tests.
	if normalizedResourceLimit(0) != defaultResourceLimit || normalizedResourceLimit(maxResourceLimit+1) != maxResourceLimit {
		t.Error("normalizedResourceLimit clamp mismatch")
	}
	if normalizedMaxSearchPages(0) != defaultMaxSearchPages || normalizedMaxSearchPages(maxAllowedSearchPages+1) != maxAllowedSearchPages {
		t.Error("normalizedMaxSearchPages clamp mismatch")
	}
	if normalizedDashboardConcurrency(0) != defaultDashboardConcurrency || normalizedDashboardConcurrency(maxDashboardConcurrency+1) != maxDashboardConcurrency {
		t.Error("normalizedDashboardConcurrency clamp mismatch")
	}
	if !parseGrafanaTime("not-a-time").IsZero() {
		t.Error("parseGrafanaTime(invalid) != zero")
	}

	// TargetConfig validation rejects out-of-range MaxSearchPages and DashboardConcurrency.
	for _, tc := range []TargetConfig{
		{ScopeID: "s", InstanceID: "i", BaseURL: "https://g.test", Token: "t", MaxSearchPages: maxAllowedSearchPages + 1, Enabled: true},
		{ScopeID: "s", InstanceID: "i", BaseURL: "https://g.test", Token: "t", DashboardConcurrency: maxDashboardConcurrency + 1, Enabled: true},
	} {
		if _, err := validateTarget(tc); err == nil {
			t.Errorf("validateTarget(%+v) = nil, want error", tc)
		}
	}

	// Endpoint 500 error propagation for each phase.
	failEndpoints := []string{
		datasourcesEndpoint,
		folderDetailPrefix + "f1",
		alertRulesEndpoint,
		contactPointsEndpoint,
		policiesEndpoint,
		activeAlertsEndpoint,
	}
	for _, failPath := range failEndpoints {
		failPath := failPath
		t.Run("500 on "+failPath, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == failPath {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				switch r.URL.Path {
				case "/api/search":
					writeJSON(t, w, []map[string]any{
						{"id": 1, "uid": "f1", "type": "dash-folder", "title": "F1"},
					})
				case "/api/folders/f1":
					writeJSON(t, w, map[string]any{"uid": "f1", "title": "F1", "updated": "2026-07-01T00:00:00Z"})
				case "/api/v1/provisioning/contact-points":
					writeJSON(t, w, []map[string]any{{"uid": "cp-1", "name": "cp-1", "type": "slack"}})
				case "/api/v1/provisioning/policies":
					writeJSON(t, w, map[string]any{})
				default:
					writeJSON(t, w, []map[string]any{})
				}
			}))
			defer server.Close()

			client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "tok", Client: server.Client()})
			if err != nil {
				t.Fatalf("NewHTTPClient() error = %v", err)
			}
			if _, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
				Provider: ProviderGrafana, ScopeID: "s", InstanceID: "i", BaseURL: server.URL, Token: "tok",
			}); err == nil {
				t.Fatalf("expected error on 500 from %s", failPath)
			}
		})
	}
}
