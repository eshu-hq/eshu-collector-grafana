// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
)

func toFactschemaEnvelope(t *testing.T, fact collector.Fact) factschema.Envelope {
	t.Helper()
	raw, err := json.Marshal(fact.Payload)
	if err != nil {
		t.Fatalf("marshal fact payload: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal fact payload: %v", err)
	}
	return factschema.Envelope{
		FactKind:         fact.Kind,
		SchemaVersion:    fact.SchemaVersion,
		StableFactKey:    fact.StableKey,
		ScopeID:          fact.SourceRef.ScopeID,
		GenerationID:     fact.SourceRef.GenerationID,
		CollectorKind:    fact.SourceRef.SourceSystem,
		SourceConfidence: string(fact.SourceConfidence),
		ObservedAt:       fact.ObservedAt,
		IsTombstone:      fact.Tombstone,
		SourceRef:        fact.SourceRef.RecordID,
		Payload:          payload,
	}
}

func TestPlaintextMetadataAndLegacyFingerprintsRoundTrip(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 7, 1, 15, 30, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			writeJSON(t, w, []map[string]any{
				{
					"id":    10,
					"uid":   "folder-payments",
					"type":  "dash-folder",
					"title": "Payments",
					"url":   "/dashboards/f/folder-payments/payments?orgId=1",
				},
				{
					"id":          42,
					"uid":         "dash-checkout",
					"type":        "dash-db",
					"title":       "Checkout Overview",
					"folderUid":   "folder-payments",
					"folderTitle": "Payments",
					"tags":        []string{"payments", "tier1"},
					"url":         "/d/dash-checkout/checkout?orgId=1&token=leak",
				},
			})
		case "/api/folders/folder-payments":
			writeJSON(t, w, map[string]any{
				"uid":     "folder-payments",
				"title":   "Payments",
				"url":     "/dashboards/f/folder-payments/payments",
				"updated": "2026-06-30T08:00:00Z",
			})
		case "/api/dashboards/uid/dash-checkout":
			writeJSON(t, w, map[string]any{
				"meta": map[string]any{
					"updated":     "2026-07-01T12:00:00Z",
					"folderUid":   "folder-payments",
					"folderTitle": "Payments",
					"url":         "/d/dash-checkout/checkout",
				},
				"dashboard": map[string]any{
					"uid":   "dash-checkout",
					"title": "Checkout Overview",
					"tags":  []string{"payments", "tier1", "slo"},
					"panels": []map[string]any{
						{
							"id":         1,
							"type":       "timeseries",
							"datasource": map[string]any{"type": "prometheus", "uid": "prom-prod"},
							"targets": []map[string]any{
								{"expr": `rate(checkout_requests_total{namespace="prod",service="checkout"}[5m])`},
							},
						},
					},
				},
			})
		case "/api/datasources":
			writeJSON(t, w, []map[string]any{
				{
					"id":        7,
					"uid":       "prom-prod",
					"name":      "Prometheus Prod",
					"type":      "prometheus",
					"url":       "https://user:pass@prom.internal:9090/api?key=secret#frag",
					"access":    "proxy",
					"isDefault": true,
				},
			})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/contact-points":
			writeJSON(t, w, []map[string]any{})
		case "/api/v1/provisioning/policies":
			writeJSON(t, w, map[string]any{})
		case "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{})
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

	claim := testClaim()
	g := testGrant()
	g.IssuedAt = fixedNow.Add(-time.Hour)
	g.ExpiresAt = fixedNow.Add(24 * time.Hour)

	res, err := source.Collect(context.Background(), claim, g)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if !res.Generation.ObservedAt.Equal(fixedNow) {
		t.Fatalf("Generation.ObservedAt = %v, want injected clock %v", res.Generation.ObservedAt, fixedNow)
	}

	var (
		gotSource     bool
		gotFolder     bool
		gotDashboard  bool
		gotDatasource bool
	)
	for _, fact := range res.Facts {
		env := toFactschemaEnvelope(t, fact)
		switch fact.Kind {
		case KindSourceInstance:
			decoded, err := factschema.DecodeObservabilitySourceInstance(env)
			if err != nil {
				t.Fatalf("DecodeObservabilitySourceInstance() error = %v", err)
			}
			if decoded.Name == nil || *decoded.Name != "grafana-prod" {
				t.Errorf("SourceInstance.Name = %v, want grafana-prod", decoded.Name)
			}
			if decoded.SanitizedURL == nil || *decoded.SanitizedURL != server.URL {
				t.Errorf("SourceInstance.SanitizedURL = %v, want %q", decoded.SanitizedURL, server.URL)
			}
			gotSource = true
		case KindObservedDashboard:
			decoded, err := factschema.DecodeObservabilityObservedDashboard(env)
			if err != nil {
				t.Fatalf("DecodeObservabilityObservedDashboard() error = %v", err)
			}
			switch decoded.ProviderObjectUID {
			case "folder-payments":
				gotFolder = true
				if decoded.Title == nil || *decoded.Title != "Payments" {
					t.Errorf("folder Title = %v, want Payments", decoded.Title)
				}
				if decoded.UpdatedAt == nil || *decoded.UpdatedAt != "2026-06-30T08:00:00Z" {
					t.Errorf("folder UpdatedAt = %v, want 2026-06-30T08:00:00Z", decoded.UpdatedAt)
				}
				if fact.Payload["url_present"] != true {
					t.Errorf("folder url_present = %v, want true", fact.Payload["url_present"])
				}
				if fact.Payload["url_fingerprint"] == nil {
					t.Errorf("folder url_fingerprint missing")
				}
			case "dash-checkout":
				gotDashboard = true
				if decoded.Title == nil || *decoded.Title != "Checkout Overview" {
					t.Errorf("dashboard Title = %v, want Checkout Overview", decoded.Title)
				}
				if decoded.FolderTitle == nil || *decoded.FolderTitle != "Payments" {
					t.Errorf("dashboard FolderTitle = %v, want Payments", decoded.FolderTitle)
				}
				if decoded.SanitizedURL == nil || *decoded.SanitizedURL != server.URL+"/d/dash-checkout/checkout" {
					t.Errorf("dashboard SanitizedURL = %v, want %q", decoded.SanitizedURL, server.URL+"/d/dash-checkout/checkout")
				}
				if decoded.UpdatedAt == nil || *decoded.UpdatedAt != "2026-07-01T12:00:00Z" {
					t.Errorf("dashboard UpdatedAt = %v, want 2026-07-01T12:00:00Z", decoded.UpdatedAt)
				}
				if wantTags := []string{"payments", "slo", "tier1"}; !reflect.DeepEqual(decoded.Tags, wantTags) {
					t.Errorf("dashboard Tags = %v, want %v", decoded.Tags, wantTags)
				}
				if fact.Payload["url_present"] != true {
					t.Errorf("dashboard url_present = %v, want true (bug fix)", fact.Payload["url_present"])
				}
				if fact.Payload["url_fingerprint"] == nil {
					t.Errorf("dashboard url_fingerprint missing (bug fix)")
				}
				if fact.Payload["title_fingerprint"] == nil {
					t.Errorf("dashboard legacy title_fingerprint missing")
				}
			case "prom-prod":
				gotDatasource = true
				if decoded.ResourceName == nil || *decoded.ResourceName != "Prometheus Prod" {
					t.Errorf("datasource ResourceName = %v, want Prometheus Prod", decoded.ResourceName)
				}
				if decoded.DatasourceType == nil || *decoded.DatasourceType != "prometheus" {
					t.Errorf("datasource DatasourceType = %v, want prometheus", decoded.DatasourceType)
				}
				if decoded.Access == nil || *decoded.Access != "proxy" {
					t.Errorf("datasource Access = %v, want proxy", decoded.Access)
				}
				if decoded.IsDefault == nil || !*decoded.IsDefault {
					t.Errorf("datasource IsDefault = %v, want true", decoded.IsDefault)
				}
				if decoded.SanitizedURL == nil || *decoded.SanitizedURL != "https://prom.internal:9090/api" {
					t.Errorf("datasource SanitizedURL = %v, want https://prom.internal:9090/api", decoded.SanitizedURL)
				}
				if fact.Payload["url_present"] != true {
					t.Errorf("datasource url_present = %v, want true (bug fix)", fact.Payload["url_present"])
				}
				if fact.Payload["url_fingerprint"] == nil {
					t.Errorf("datasource url_fingerprint missing (bug fix)")
				}
			}
		}
	}
	if !gotSource || !gotFolder || !gotDashboard || !gotDatasource {
		t.Fatalf("missing expected facts: source=%v folder=%v dashboard=%v datasource=%v", gotSource, gotFolder, gotDashboard, gotDatasource)
	}
}

func TestEnvelopeSanitizesSourceRefURI(t *testing.T) {
	t.Parallel()

	ctx := testEnvelopeContext()
	ctx.SourceURI = "https://admin:SUPER-SECRET@grafana.example.test:3000/subpath?api_key=SECRET-KEY#frag"

	fact, err := NewSourceInstanceEnvelope(ctx, CollectionStats{})
	if err != nil {
		t.Fatalf("NewSourceInstanceEnvelope() error = %v", err)
	}
	wantURI := "https://grafana.example.test:3000/subpath"
	if fact.SourceRef.URI != wantURI {
		t.Fatalf("SourceRef.URI = %q, want %q", fact.SourceRef.URI, wantURI)
	}
	if got := fact.Payload["sanitized_url"]; got != wantURI {
		t.Fatalf("payload sanitized_url = %v, want %q", got, wantURI)
	}
}

func TestExtractRuleQuerySignalsHandlesEmptyQueryDatasourceUIDAndModelDatasource(t *testing.T) {
	t.Parallel()

	queries := []alertRuleQuery{
		{
			RefID:         "E",
			DatasourceUID: "",
			Model: map[string]any{
				"datasource": map[string]any{"uid": "__expr__", "type": "__expr__"},
				"expr":       "ignored_math_metric > 1",
			},
		},
		{
			RefID:         "E2",
			DatasourceUID: "",
			Model: map[string]any{
				"datasource": "-100",
				"expr":       "ignored_legacy_expr_metric > 1",
			},
		},
		{
			RefID:         "A",
			DatasourceUID: "",
			Model: map[string]any{
				"expr": `rate(checkout_orders_total{service="checkout",namespace="prod"}[5m])`,
			},
		},
		{
			RefID:         "B",
			DatasourceUID: "",
			Model: map[string]any{
				"datasource": map[string]any{"uid": "prom-main", "type": "prometheus"},
				"expr":       `sum(payment_errors_total{service="payments"})`,
			},
		},
	}

	expr, metrics, _ := extractRuleQuerySignals(queries, nil)
	wantExpr := `rate(checkout_orders_total{service="checkout",namespace="prod"}[5m])`
	if expr != wantExpr {
		t.Fatalf("primary expression = %q, want %q", expr, wantExpr)
	}
	wantMetrics := []string{"checkout_orders_total", "payment_errors_total"}
	if !reflect.DeepEqual(metrics, wantMetrics) {
		t.Fatalf("ReferencedMetrics = %v, want %v", metrics, wantMetrics)
	}
}

func TestExtractMetricsFromQueryResetsSkipNextParenGroupWhenNotFollowedByParen(t *testing.T) {
	t.Parallel()

	out := map[string]struct{}{}
	extractMetricsFromQuery(
		`http_requests_total / on(job) group_left sum(kube_pod_info{namespace="prod"}) + on(instance) group_right rate(node_cpu_seconds_total[5m])`,
		out,
	)
	got := sortedKeys(out, 0)
	want := []string{"http_requests_total", "kube_pod_info", "node_cpu_seconds_total"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("extracted metrics = %v, want %v", got, want)
	}
}
