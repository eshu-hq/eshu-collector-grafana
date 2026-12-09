// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func TestHTTPClientFetchesDashboardDetailsWithBoundedConcurrency(t *testing.T) {
	t.Parallel()

	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)

	const totalDashboards = 8
	const concurrencyCap = 2

	searchItems := make([]map[string]any, 0, totalDashboards)
	for i := 1; i <= totalDashboards; i++ {
		searchItems = append(searchItems, map[string]any{
			"id":    i,
			"uid":   fmt.Sprintf("dash-%d", i),
			"type":  "dash-db",
			"title": fmt.Sprintf("Dashboard %d", i),
			"url":   fmt.Sprintf("/d/dash-%d", i),
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			writeJSON(t, w, searchItems)
		case r.URL.Path == "/api/datasources":
			writeJSON(t, w, []map[string]any{
				{"uid": "prom-1", "name": "Prometheus One", "type": "prometheus", "url": "https://prom1.internal"},
				{"uid": "loki-1", "name": "Loki One", "type": "loki", "url": "https://loki1.internal"},
			})
		case strings.HasPrefix(r.URL.Path, "/api/dashboards/uid/"):
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)

			uid := strings.TrimPrefix(r.URL.Path, "/api/dashboards/uid/")
			switch uid {
			case "dash-7":
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			case "dash-8":
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			writeJSON(t, w, map[string]any{
				"meta": map[string]any{
					"updated":     "2026-07-02T10:00:00Z",
					"folderUid":   "folder-core",
					"folderTitle": "Core Platform",
				},
				"dashboard": map[string]any{
					"uid":   uid,
					"title": "Detail " + uid,
					"tags":  []string{"core", "sre"},
					"panels": []map[string]any{
						{
							"id":         1,
							"type":       "timeseries",
							"datasource": map[string]any{"type": "prometheus", "uid": "prom-1"},
							"targets": []map[string]any{
								{
									"expr": `histogram_quantile(0.95, sum by (le, service) (rate(http_request_duration_seconds_bucket{namespace="prod",job="api-gw",service=~"checkout|payments",secret_label="ignored"}[5m])))`,
								},
							},
						},
						{
							"id":   2,
							"type": "row",
							"panels": []map[string]any{
								{
									"id":         3,
									"type":       "logs",
									"datasource": map[string]any{"type": "loki", "uid": "loki-1"},
									"targets": []map[string]any{
										{
											"expr": `rate({app="gateway",deployment="gw-canary"}[1m])`,
										},
									},
								},
							},
						},
					},
				},
			})
		case r.URL.Path == "/api/v1/provisioning/alert-rules",
			r.URL.Path == "/api/v1/provisioning/contact-points",
			r.URL.Path == "/api/alertmanager/grafana/api/v2/alerts":
			writeJSON(t, w, []map[string]any{})
		case r.URL.Path == "/api/v1/provisioning/policies":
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
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	result, err := client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider:             ProviderGrafana,
		ScopeID:              "grafana:prod",
		InstanceID:           "grafana-prod",
		BaseURL:              server.URL,
		Token:                "grafana-token",
		ResourceLimit:        50,
		DashboardConcurrency: concurrencyCap,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if peak := maxInFlight.Load(); peak > concurrencyCap {
		t.Fatalf("max in-flight dashboard fetches = %d, want <= %d", peak, concurrencyCap)
	}
	if !result.Stats.Partial {
		t.Fatal("Stats.Partial = false, want true because dash-7 (403) and dash-8 (404) degraded")
	}

	var dash1 Resource
	for _, r := range result.Resources {
		if r.UID == "dash-1" {
			dash1 = r
			break
		}
	}
	if dash1.PanelCount == nil || *dash1.PanelCount != 2 {
		t.Fatalf("dash-1 PanelCount = %v, want 2 (excluding row container)", dash1.PanelCount)
	}
	if want := []string{"loki-1", "prom-1"}; !reflect.DeepEqual(dash1.DatasourceUIDs, want) {
		t.Errorf("dash-1 DatasourceUIDs = %v, want %v", dash1.DatasourceUIDs, want)
	}
	if want := []string{"Loki One", "Prometheus One"}; !reflect.DeepEqual(dash1.DatasourceNames, want) {
		t.Errorf("dash-1 DatasourceNames = %v, want %v", dash1.DatasourceNames, want)
	}
	if want := []string{"loki", "prometheus"}; !reflect.DeepEqual(dash1.DatasourceTypes, want) {
		t.Errorf("dash-1 DatasourceTypes = %v, want %v", dash1.DatasourceTypes, want)
	}
	if want := []string{"http_request_duration_seconds_bucket"}; !reflect.DeepEqual(dash1.ReferencedMetrics, want) {
		t.Errorf("dash-1 ReferencedMetrics = %v, want %v", dash1.ReferencedMetrics, want)
	}
	if len(dash1.ReferencedQueries) != 2 {
		t.Errorf("dash-1 ReferencedQueries = %v, want 2 queries", dash1.ReferencedQueries)
	}
	wantLabels := []observabilityv1.LabelValueSet{
		{Name: "app", Values: []string{"gateway"}},
		{Name: "deployment", Values: []string{"gw-canary"}},
		{Name: "job", Values: []string{"api-gw"}},
		{Name: "namespace", Values: []string{"prod"}},
		{Name: "service", Values: []string{"checkout", "payments"}},
	}
	if !reflect.DeepEqual(dash1.ReferencedLabels, wantLabels) {
		t.Errorf("dash-1 ReferencedLabels = %#v, want %#v", dash1.ReferencedLabels, wantLabels)
	}

	// Verify scoped warnings were emitted for dash-7 (403) and dash-8 (404).
	found403 := false
	found404 := false
	for _, w := range result.Warnings {
		if w.ResourceClass == ResourceClassDashboard && w.ResourceID == "dash-7" && w.Reason == WarningPermissionHidden {
			found403 = true
		}
		if w.ResourceClass == ResourceClassDashboard && w.ResourceID == "dash-8" && w.Reason == WarningUnsupported {
			found404 = true
		}
	}
	if !found403 || !found404 {
		t.Fatalf("missing scoped dashboard detail warnings: found403=%v found404=%v warnings=%#v", found403, found404, result.Warnings)
	}
}

func TestHTTPClientDashboardDetailsRespectsContextCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search":
			writeJSON(t, w, []map[string]any{
				{"id": 1, "uid": "dash-slow", "type": "dash-db", "title": "Slow"},
			})
		case r.URL.Path == "/api/datasources":
			writeJSON(t, w, []map[string]any{})
		case strings.HasPrefix(r.URL.Path, "/api/dashboards/uid/"):
			cancel()
			<-r.Context().Done()
		default:
			writeJSON(t, w, []map[string]any{})
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Token:   "grafana-token",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	_, err = client.CollectObservedMetadata(ctx, TargetConfig{
		Provider:   ProviderGrafana,
		ScopeID:    "grafana:prod",
		InstanceID: "grafana-prod",
		BaseURL:    server.URL,
		Token:      "grafana-token",
	})
	if err == nil {
		t.Fatal("CollectObservedMetadata(canceled) error = nil, want cancellation error")
	}
}

func TestHTTPClientDashboardDetailsPreservesRootAuthErrorOverCancellation(t *testing.T) {
	t.Parallel()

	dash1Started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			writeJSON(t, w, []map[string]any{
				{"id": 1, "uid": "dash-1", "type": "dash-db", "title": "Stalled Dashboard"},
				{"id": 2, "uid": "dash-2", "type": "dash-db", "title": "Unauthorized Dashboard"},
			})
		case "/api/datasources":
			writeJSON(t, w, []map[string]any{})
		case "/api/dashboards/uid/dash-1":
			close(dash1Started)
			<-r.Context().Done()
		case "/api/dashboards/uid/dash-2":
			<-dash1Started
			http.Error(w, "unauthorized", http.StatusUnauthorized)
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
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	_, err = client.CollectObservedMetadata(context.Background(), TargetConfig{
		Provider:             ProviderGrafana,
		ScopeID:              "grafana:prod",
		InstanceID:           "grafana-prod",
		BaseURL:              server.URL,
		Token:                "grafana-token",
		DashboardConcurrency: 2,
	})
	if err == nil {
		t.Fatal("CollectObservedMetadata() error = nil, want 401 GrafanaError")
	}
	var gErr GrafanaError
	if !errors.As(err, &gErr) || gErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("CollectObservedMetadata() error = %v (%T), want GrafanaError with StatusCode 401", err, err)
	}
	failure := classifiedProviderFailure(err)
	if got := failure.FailureClass(); got != FailureAuthDenied {
		t.Fatalf("classifiedProviderFailure().FailureClass() = %q, want %q", got, FailureAuthDenied)
	}
}
