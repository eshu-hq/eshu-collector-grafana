// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
)

func TestCollectContactPointsAndPoliciesWarningsProduceUniqueStableKeys(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 7, 1, 16, 0, 0, 0, time.UTC)

	t.Run("dual 403 on contact-points and policies skips policies and stays validator-clean", func(t *testing.T) {
		t.Parallel()

		policiesCalled := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/search", "/api/datasources", "/api/v1/provisioning/alert-rules", "/api/alertmanager/grafana/api/v2/alerts":
				writeJSON(t, w, []map[string]any{})
			case "/api/v1/provisioning/contact-points":
				http.Error(w, "forbidden", http.StatusForbidden)
			case "/api/v1/provisioning/policies":
				policiesCalled = true
				http.Error(w, "forbidden", http.StatusForbidden)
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
		if policiesCalled {
			t.Fatal("policies endpoint was called when contact-points returned no contact points")
		}
		if _, err := collector.NewValidator(grantContract()).ValidateResult(res); err != nil {
			t.Fatalf("ValidateResult() error = %v, want validator-clean output with unique StableKeys", err)
		}
		assertUniqueStableKeys(t, res.Facts)
	})

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		status := status
		t.Run("contact-points succeeds and policies degrades", func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/search", "/api/datasources", "/api/v1/provisioning/alert-rules", "/api/alertmanager/grafana/api/v2/alerts":
					writeJSON(t, w, []map[string]any{})
				case "/api/v1/provisioning/contact-points":
					writeJSON(t, w, []map[string]any{
						{"uid": "cp-1", "name": "sre-slack", "type": "slack", "settings": map[string]any{"recipient": "#sre"}},
					})
				case "/api/v1/provisioning/policies":
					http.Error(w, http.StatusText(status), status)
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
				t.Fatalf("ValidateResult(policies=%d) error = %v, want validator-clean output", status, err)
			}
			assertUniqueStableKeys(t, res.Facts)

			foundPolicyWarning := false
			for _, fact := range res.Facts {
				if fact.Kind == KindCoverageWarning && fact.Payload["provider_object_uid"] == "notification_policies" {
					foundPolicyWarning = true
				}
			}
			if !foundPolicyWarning {
				t.Fatalf("missing coverage warning with provider_object_uid=notification_policies for status %d", status)
			}
		})
	}
}

func TestCollectActiveAlertsSetsPendingRuleStateWhenOnlyPending(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search", "/api/datasources", "/api/v1/provisioning/contact-points":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{
				{"uid": "rule-pending-only", "title": "Pending Only"},
				{"uid": "rule-mixed", "title": "Mixed Pending And Firing"},
			})
		case "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{
				{
					"fingerprint": "fp-p1",
					"status":      map[string]any{"state": "unprocessed"},
					"labels":      map[string]any{"__alert_rule_uid__": "rule-pending-only"},
				},
				{
					"fingerprint": "fp-m1",
					"status":      map[string]any{"state": "pending"},
					"labels":      map[string]any{"__alert_rule_uid__": "rule-mixed"},
				},
				{
					"fingerprint": "fp-m2",
					"status":      map[string]any{"state": "active"},
					"labels":      map[string]any{"__alert_rule_uid__": "rule-mixed"},
				},
			})
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Token: "tok", Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	res, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider: ProviderGrafana, ScopeID: "grafana:prod", InstanceID: "prod", BaseURL: server.URL, Token: "tok",
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}

	states := map[string]string{}
	counts := map[string]int{}
	for _, r := range res.Rules {
		states[r.UID] = r.State
		if r.ActiveAlertCount != nil {
			counts[r.UID] = *r.ActiveAlertCount
		}
	}
	if states["rule-pending-only"] != "pending" || counts["rule-pending-only"] != 1 {
		t.Fatalf("rule-pending-only state=%q count=%d, want state=pending count=1", states["rule-pending-only"], counts["rule-pending-only"])
	}
	if states["rule-mixed"] != "firing" || counts["rule-mixed"] != 2 {
		t.Fatalf("rule-mixed state=%q count=%d, want state=firing count=2", states["rule-mixed"], counts["rule-mixed"])
	}
}

func assertUniqueStableKeys(t *testing.T, facts []collector.Fact) {
	t.Helper()
	seen := make(map[string]string, len(facts))
	for _, f := range facts {
		if prev, dup := seen[f.StableKey]; dup {
			t.Fatalf("duplicate StableKey %q shared by %q and %q", f.StableKey, prev, f.Kind)
		}
		seen[f.StableKey] = f.Kind
	}
}
