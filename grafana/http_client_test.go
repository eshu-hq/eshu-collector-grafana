// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHTTPClientCollectObservedMetadataUsesBoundedGrafanaEndpoints(t *testing.T) {
	t.Parallel()

	var (
		reqMu     sync.Mutex
		requested []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer grafana-token" {
			t.Fatalf("Authorization = %q, want bearer token", got)
		}
		reqMu.Lock()
		requested = append(requested, r.URL.String())
		reqMu.Unlock()
		switch r.URL.Path {
		case "/api/search":
			if got := r.URL.Query().Get("limit"); got != "2" {
				t.Fatalf("search limit = %q, want 2", got)
			}
			if r.URL.Query().Get("page") == "2" {
				writeJSON(t, w, []map[string]any{{
					"uid":       "dash-checkout",
					"type":      "dash-db",
					"title":     "Checkout Latency",
					"folderUid": "folder-prod",
					"url":       "/d/dash-checkout?secret=hidden",
				}})
				return
			}
			writeJSON(t, w, []map[string]any{
				{
					"uid":       "folder-prod",
					"type":      "dash-folder",
					"title":     "Production",
					"url":       "/dashboards/f/folder-prod?token=secret",
					"isStarred": true,
				},
				{
					"uid":       "dash-checkout",
					"type":      "dash-db",
					"title":     "Checkout Latency",
					"folderUid": "folder-prod",
					"url":       "/d/dash-checkout?secret=hidden",
				},
			})
		case "/api/datasources":
			writeJSON(t, w, []map[string]any{{
				"uid":               "prometheus-prod",
				"name":              "prod-prometheus",
				"type":              "prometheus",
				"url":               "https://user:secret@prometheus.example.internal/api?token=leak",
				"access":            "proxy",
				"isDefault":         true,
				"basicAuth":         true,
				"basicAuthPassword": "ds-secret-password",
				"secureJsonFields":  map[string]any{"password": true},
				"jsonData":          map[string]any{"httpHeaderName1": "X-Scope-OrgID"},
			}})
		case "/api/folders/folder-prod":
			writeJSON(t, w, map[string]any{
				"uid":     "folder-prod",
				"title":   "Production",
				"updated": "2026-06-01T11:00:00Z",
			})
		case "/api/dashboards/uid/dash-checkout":
			writeJSON(t, w, map[string]any{
				"meta": map[string]any{
					"updated":     "2026-06-01T11:30:00Z",
					"folderUid":   "folder-prod",
					"folderTitle": "Production",
				},
				"dashboard": map[string]any{
					"uid":   "dash-checkout",
					"title": "Checkout Latency",
					"panels": []map[string]any{
						{"id": 1, "type": "timeseries", "datasource": map[string]any{"uid": "prometheus-prod", "type": "prometheus"}},
					},
				},
			})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{{
				"uid":           "rule-checkout-latency",
				"title":         "Checkout Latency",
				"ruleGroup":     "checkout.rules",
				"folderUID":     "folder-prod",
				"condition":     "B",
				"data":          []map[string]any{{"model": map[string]any{"expr": "up"}}},
				"updated":       "2026-06-01T12:05:00Z",
				"for":           "5m",
				"noDataState":   "OK",
				"execErrState":  "Error",
				"contactPoint":  "oncall@example.com",
				"notification":  "https://hooks.example.internal/secret",
				"datasourceUid": "prometheus-prod",
			}})
		case "/api/v1/provisioning/contact-points":
			writeJSON(t, w, []map[string]any{
				{"uid": "cp-sre", "name": "sre-slack", "type": "slack", "settings": map[string]any{"recipient": "#sre-alerts"}},
			})
		case "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Token:   "grafana-token",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}

	result, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider:         ProviderGrafana,
		ScopeID:          "grafana:instance:prod",
		InstanceID:       "grafana-prod",
		BaseURL:          server.URL,
		Token:            "grafana-token",
		ResourceLimit:    2,
		DeclaredUIDs:     map[string]struct{}{"dash-checkout": {}},
		StaleAfter:       time.Hour,
		ObservedOnlyHint: true,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil", err)
	}
	if got, want := len(result.Resources), 3; got != want {
		t.Fatalf("len(Resources) = %d, want %d", got, want)
	}
	if got, want := len(result.Rules), 1; got != want {
		t.Fatalf("len(Rules) = %d, want %d", got, want)
	}
	if got, want := result.Stats.PagesFetched, 9; got != want {
		t.Fatalf("PagesFetched = %d, want %d", got, want)
	}
	if got := result.Resources[1].DeclaredMatchState; got != MatchStateMatchedDeclared {
		t.Fatalf("dashboard DeclaredMatchState = %q, want %q", got, MatchStateMatchedDeclared)
	}
	if got := result.Resources[2].URL; got != "" {
		t.Fatalf("datasource raw URL = %q, want omitted", got)
	}
	if got := result.Resources[2].SanitizedURL; got != "https://prometheus.example.internal/api" {
		t.Fatalf("datasource SanitizedURL = %q, want https://prometheus.example.internal/api", got)
	}
	if !result.Resources[2].URLRedacted {
		t.Fatal("datasource URLRedacted = false, want true")
	}
	if !result.Rules[0].QueryModelRedacted {
		t.Fatal("rule QueryModelRedacted = false, want true")
	}
	if !result.Rules[0].ContactPointRedacted || !result.Rules[0].NotificationURLRedacted {
		t.Fatal("rule contact/notification redaction flags = false, want true")
	}
	rendered := strings.ToLower(anyJSON(t, result))
	for _, forbidden := range []string{"ds-secret-password", "token=leak", "user:secret", "oncall@example.com", "hooks.example.internal", "secret=hidden"} {
		if strings.Contains(rendered, strings.ToLower(forbidden)) {
			t.Fatalf("result leaked forbidden value %q: %s", forbidden, rendered)
		}
	}
	seenPaths := map[string]bool{}
	for _, p := range requested {
		seenPaths[p] = true
	}
	for _, want := range []string{
		"/api/search?limit=2&page=1",
		"/api/search?limit=2&page=2",
		"/api/datasources",
		"/api/folders/folder-prod",
		"/api/dashboards/uid/dash-checkout",
		"/api/v1/provisioning/alert-rules",
		"/api/v1/provisioning/contact-points",
		"/api/v1/provisioning/policies",
		"/api/alertmanager/grafana/api/v2/alerts",
	} {
		if !seenPaths[want] {
			t.Fatalf("missing expected request path %q in %v", want, requested)
		}
	}
}

func TestHTTPClientConvertsPermissionAndRateLimitToWarnings(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			http.Error(w, "hidden", http.StatusForbidden)
		case "/api/datasources":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"rate limited"}`))
		case "/api/v1/provisioning/alert-rules":
			http.Error(w, "unsupported", http.StatusNotFound)
		case "/api/v1/provisioning/contact-points", "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "grafana-token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}

	result, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider:      ProviderGrafana,
		ScopeID:       "grafana:instance:prod",
		InstanceID:    "grafana-prod",
		BaseURL:       server.URL,
		Token:         "grafana-token",
		ResourceLimit: 50,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil partial result", err)
	}
	if !result.Stats.Partial {
		t.Fatal("Partial = false, want true")
	}
	assertWarningReason(t, result.Warnings, WarningPermissionHidden)
	assertWarningReason(t, result.Warnings, WarningRateLimited)
	assertWarningReason(t, result.Warnings, WarningUnsupported)
	if got, want := result.Stats.RateLimits, 3; got != want {
		t.Fatalf("RateLimits = %d, want %d", got, want)
	}
	if got, want := result.Stats.Retries, 2; got != want {
		t.Fatalf("Retries = %d, want %d", got, want)
	}
}

func TestHTTPClientRetriesRateLimitedSearchBeforeWarning(t *testing.T) {
	t.Parallel()

	searchRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			searchRequests++
			if searchRequests == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			writeJSON(t, w, []map[string]any{})
		case "/api/datasources", "/api/v1/provisioning/alert-rules", "/api/v1/provisioning/contact-points", "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "grafana-token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}

	result, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider:      ProviderGrafana,
		ScopeID:       "grafana:instance:prod",
		InstanceID:    "grafana-prod",
		BaseURL:       server.URL,
		Token:         "grafana-token",
		ResourceLimit: 50,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil", err)
	}
	if got, want := searchRequests, 2; got != want {
		t.Fatalf("search requests = %d, want %d", got, want)
	}
	if got, want := result.Stats.Retries, 1; got != want {
		t.Fatalf("Retries = %d, want %d", got, want)
	}
	if got, want := result.Stats.RateLimits, 1; got != want {
		t.Fatalf("RateLimits = %d, want %d", got, want)
	}
	if result.Stats.Partial {
		t.Fatal("Partial = true, want successful retry to avoid partial warning")
	}
}

func TestHTTPClientMarksStaleAlertRules(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search", "/api/datasources", "/api/v1/provisioning/contact-points", "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{{
				"uid":       "rule-stale",
				"title":     "Stale Alert",
				"ruleGroup": "checkout.rules",
				"updated":   "2000-01-01T00:00:00Z",
			}})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "grafana-token", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}

	result, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider:      ProviderGrafana,
		ScopeID:       "grafana:instance:prod",
		InstanceID:    "grafana-prod",
		BaseURL:       server.URL,
		Token:         "grafana-token",
		ResourceLimit: 50,
		StaleAfter:    time.Minute,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil", err)
	}
	if got, want := len(result.Rules), 1; got != want {
		t.Fatalf("len(Rules) = %d, want %d", got, want)
	}
	if got := result.Rules[0].FreshnessState; got != FreshnessStale {
		t.Fatalf("FreshnessState = %q, want %q", got, FreshnessStale)
	}
	if got := result.Rules[0].Outcome; got != OutcomeStale {
		t.Fatalf("Outcome = %q, want %q", got, OutcomeStale)
	}
	assertWarningReason(t, result.Warnings, WarningStale)
}

func TestNewHTTPClientRejectsUnsafeBaseURL(t *testing.T) {
	t.Parallel()

	_, err := NewHTTPClient(HTTPClientConfig{BaseURL: "https://user:pass@grafana.example.internal", Token: "token"})
	if err == nil {
		t.Fatal("NewHTTPClient() error = nil, want credentials rejected")
	}
}

func TestNewHTTPClientEnforcesHTTPSForNonLoopbackHosts(t *testing.T) {
	t.Parallel()

	rejected := []string{
		"http://example.com",
		"http://example.com:3000",
		"HTTP://example.com",
		"http://10.0.0.1",
		"http://10.0.0.1:3000",
		"http://[2001:db8::1]",
		"http://[2001:db8::1]:3000",
		"http://localho\u017ft",
		"http://localhost.example.com",
		"http://evil.localhost",
		"http://127.0.0.1.example.com",
		"http://localhost.",
		"http://0.0.0.0",
		"http://[::]",
	}
	for _, rawURL := range rejected {
		t.Run("reject_"+rawURL, func(t *testing.T) {
			t.Parallel()
			_, err := NewHTTPClient(HTTPClientConfig{BaseURL: rawURL, Token: "token"})
			if err == nil {
				t.Fatalf("NewHTTPClient(%q) error = nil, want non-loopback HTTP rejection", rawURL)
			}
			if !strings.Contains(err.Error(), "base_url must use https unless the host is loopback") {
				t.Fatalf("NewHTTPClient(%q) error = %q, want loopback HTTPS message", rawURL, err.Error())
			}
			if strings.Contains(err.Error(), "example.com") {
				t.Fatalf("NewHTTPClient(%q) error = %q, must not leak hostname", rawURL, err.Error())
			}
		})
	}

	allowed := []string{
		"http://localhost",
		"http://localhost:3000",
		"http://LOCALHOST:3000",
		"http://127.0.0.1",
		"http://127.0.0.1:3000",
		"http://127.0.0.2:3000",
		"http://[::1]",
		"http://[::1]:3000",
		"https://example.com",
		"https://10.0.0.1",
		"https://[2001:db8::1]",
	}
	for _, rawURL := range allowed {
		t.Run("allow_"+rawURL, func(t *testing.T) {
			t.Parallel()
			if _, err := NewHTTPClient(HTTPClientConfig{BaseURL: rawURL, Token: "token"}); err != nil {
				t.Fatalf("NewHTTPClient(%q) error = %v, want nil", rawURL, err)
			}
		})
	}
}

func TestClassifiedProviderFailureMarksRateLimitRetryable(t *testing.T) {
	t.Parallel()

	err := HTTPError{StatusCode: http.StatusTooManyRequests, Message: "slow down"}
	failure := classifiedProviderFailure(err)
	if failure.FailureClass() != FailureRateLimited {
		t.Fatalf("FailureClass() = %q, want %q", failure.FailureClass(), FailureRateLimited)
	}
	if !errors.Is(failure, err) {
		t.Fatalf("classifiedProviderFailure() does not wrap original error")
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Fatalf("encode json: %v", err)
	}
}

func anyJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(data)
}

func assertWarningReason(t *testing.T, warnings []Warning, reason string) {
	t.Helper()
	for _, warning := range warnings {
		if warning.Reason == reason {
			return
		}
	}
	t.Fatalf("missing warning reason %q in %#v", reason, warnings)
}
