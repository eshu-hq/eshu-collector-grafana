// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
	"github.com/eshu-hq/eshu-sdk/factschema/fixturepack"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
)

const (
	conformanceFixturePath    = "testdata/conformance/producer-fixture.json"
	conformanceFixturePinPath = "testdata/conformance/producer-fixture.pin.json"
	conformanceGrafanaBaseURL = "https://grafana.example.test"
)

// rewriteHostTransport routes requests for the canonical placeholder Grafana
// origin to the local httptest.Server while keeping TargetConfig.BaseURL
// deterministic across runs so content-derived freshness hints never depend on
// an ephemeral loopback port.
type rewriteHostTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = t.target.Scheme
	clone.URL.Host = t.target.Host
	return t.base.RoundTrip(clone)
}

func TestProducerFixtureConformance(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(newConformanceGrafanaHandler(t))
	defer ts.Close()

	serverURL, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("parse httptest server URL: %v", err)
	}
	httpClient := &http.Client{
		Transport: rewriteHostTransport{
			target: serverURL,
			base:   ts.Client().Transport,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	fixedNow := time.Date(2026, 7, 1, 16, 0, 0, 0, time.UTC)
	fixedDeadline := time.Date(2026, 7, 1, 17, 0, 0, 0, time.UTC)
	contract := Contract()

	collect := func() (sdk.Result, error) {
		handler := Handler{
			Now: func() time.Time { return fixedNow },
			Getenv: func(key string) string {
				switch key {
				case "GRAFANA_TOKEN":
					return "synthetic-grafana-token"
				case InstanceIDEnv:
					return "collector-grafana"
				default:
					return ""
				}
			},
			NewClient: func(target grafana.TargetConfig) (grafana.EvidenceClient, error) {
				return grafana.NewHTTPClient(grafana.HTTPClientConfig{
					BaseURL: target.BaseURL,
					Token:   target.Token,
					Client:  httpClient,
					Now:     func() time.Time { return fixedNow },
				})
			},
		}
		res := handler.Handle(context.Background(), Request{
			ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
			Claim: sdk.Claim{
				ComponentID:   ComponentID,
				InstanceID:    "collector-grafana",
				CollectorKind: CollectorKind,
				SourceSystem:  SourceSystem,
				Scope: sdk.Scope{
					ID:   "grafana:prod",
					Kind: grafana.ScopeKindGrafanaInstance,
				},
				SourceRunID:  "conformance-run-1",
				GenerationID: "grafana:conformance-gen-1",
				WorkItemID:   "conformance-work-1",
				FencingToken: "fence-1",
				Attempt:      1,
				Deadline:     fixedDeadline,
				ConfigHandle: "conformance-config-1",
			},
			Contract: contract,
			Config: map[string]any{
				"provider": "grafana",
				"scope_id": "grafana:prod",
				"targets": []any{
					map[string]any{
						"provider":       "grafana",
						"scope_id":       "grafana:prod",
						"instance_id":    "grafana-prod",
						"base_url":       conformanceGrafanaBaseURL,
						"token_env":      "GRAFANA_TOKEN",
						"resource_limit": 50,
						"stale_after":    "24h",
						"declared_uids":  []any{"dash-checkout"},
						"enabled":        true,
					},
				},
			},
		})
		if res.State != sdk.ResultComplete {
			return sdk.Result{}, fmt.Errorf("unexpected result state %q (statuses=%+v)", res.State, res.Statuses)
		}
		return res, nil
	}

	manifest := loadConformanceManifest(t)
	opts := conformance.VerifyProducerFixtureOptions{
		ProducerFixtureOptions: conformance.ProducerFixtureOptions{
			PayloadSchemas:          fixturepack.Schemas(),
			Contract:                &contract,
			Manifest:                &manifest,
			CoreFacts:               trustedCoreFacts(manifest),
			ReservedFactKinds:       FactKinds(),
			EnforcePlaceholderHosts: true,
			HostRewrites: map[string]string{
				ts.URL: conformanceGrafanaBaseURL,
			},
		},
		Collect: collect,
	}

	if os.Getenv("ESHU_UPDATE_PRODUCER_FIXTURE") == "1" {
		artifact, err := conformance.VerifyProducerFixture(opts)
		if err != nil {
			t.Fatalf("VerifyProducerFixture(update) error = %v", err)
		}
		writeConformanceFixtures(t, artifact)
	}

	committedJSON, err := os.ReadFile(conformanceFixturePath)
	if err != nil {
		t.Fatalf("read committed fixture %s: %v", conformanceFixturePath, err)
	}
	committedPinBytes, err := os.ReadFile(conformanceFixturePinPath)
	if err != nil {
		t.Fatalf("read committed pin %s: %v", conformanceFixturePinPath, err)
	}
	var committedPin conformance.ProducerFixturePin
	if err := json.Unmarshal(committedPinBytes, &committedPin); err != nil {
		t.Fatalf("decode committed pin %s: %v", conformanceFixturePinPath, err)
	}

	opts.CommittedJSON = committedJSON
	opts.CommittedSHA256 = committedPin.SHA256

	artifact, err := conformance.VerifyProducerFixture(opts)
	if err != nil {
		t.Fatalf("VerifyProducerFixture() error = %v", err)
	}

	if committedPin.SchemaVersion != conformance.ProducerFixturePinSchemaVersion {
		t.Errorf("pin schema_version = %q, want %q", committedPin.SchemaVersion, conformance.ProducerFixturePinSchemaVersion)
	}
	if committedPin.FixturePath != conformanceFixturePath {
		t.Errorf("pin fixture_path = %q, want %q", committedPin.FixturePath, conformanceFixturePath)
	}
	if committedPin.FactCount != artifact.FactCount {
		t.Errorf("pin fact_count = %d, want %d", committedPin.FactCount, artifact.FactCount)
	}
	if !slices.Equal(committedPin.FactKinds, artifact.FactKinds) {
		t.Errorf("pin fact_kinds = %v, want %v", committedPin.FactKinds, artifact.FactKinds)
	}

	verifyEmittedKindsMatchManifest(t, artifact.FactKinds)
}

func verifyEmittedKindsMatchManifest(t *testing.T, emittedKinds []string) {
	t.Helper()

	manifest := loadManifest(t)
	declared := make([]string, 0, len(manifest.Spec.EmittedFacts))
	declaredSet := make(map[string]struct{}, len(manifest.Spec.EmittedFacts))
	for _, family := range manifest.Spec.EmittedFacts {
		declared = append(declared, family.Kind)
		declaredSet[family.Kind] = struct{}{}
	}
	slices.Sort(declared)
	for _, kind := range emittedKinds {
		if _, ok := declaredSet[kind]; !ok {
			t.Errorf("emitted fact kind %q is not declared in manifest.yaml", kind)
		}
		if _, ok := fixturepack.SchemaFor(kind); !ok {
			t.Errorf("emitted fact kind %q has no schema in fixturepack", kind)
		}
	}
	if !slices.Equal(emittedKinds, declared) {
		t.Errorf("emitted fact kinds = %v, want full manifest coverage %v", emittedKinds, declared)
	}
}

func writeConformanceFixtures(t *testing.T, artifact conformance.ProducerFixtureArtifact) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(conformanceFixturePath), 0o755); err != nil {
		t.Fatalf("mkdir conformance fixture dir: %v", err)
	}
	if err := os.WriteFile(conformanceFixturePath, artifact.CanonicalJSON, 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", conformanceFixturePath, err)
	}
	pin := artifact.Pin(conformanceFixturePath)
	pinBytes, err := json.MarshalIndent(pin, "", "  ")
	if err != nil {
		t.Fatalf("marshal pin: %v", err)
	}
	pinBytes = append(pinBytes, '\n')
	if err := os.WriteFile(conformanceFixturePinPath, pinBytes, 0o644); err != nil {
		t.Fatalf("write pin %s: %v", conformanceFixturePinPath, err)
	}
}

func newConformanceGrafanaHandler(t *testing.T) http.Handler {
	t.Helper()

	writeJSON := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode mock grafana response: %v", err)
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s for %s", r.Method, r.URL.Path)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer synthetic-grafana-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/search":
			writeJSON(w, []map[string]any{
				{
					"id":    1,
					"uid":   "folder-ops",
					"type":  "dash-folder",
					"title": "Operations",
					"url":   "/dashboards/f/folder-ops",
				},
				{
					"id":          2,
					"uid":         "dash-checkout",
					"type":        "dash-db",
					"title":       "Checkout Overview",
					"folderUid":   "folder-ops",
					"folderTitle": "Operations",
					"tags":        []string{"checkout", "prod"},
					"url":         "/d/dash-checkout/checkout-overview",
				},
			})
		case "/api/datasources":
			writeJSON(w, []map[string]any{
				{
					"id":                10,
					"uid":               "prom-main",
					"name":              "Prom Main",
					"type":              "prometheus",
					"url":               "https://prometheus.example.test/api",
					"access":            "proxy",
					"isDefault":         true,
					"basicAuthPassword": "placeholder-password-never-emitted",
				},
			})
		case "/api/folders/folder-ops":
			writeJSON(w, map[string]any{
				"uid":     "folder-ops",
				"title":   "Operations",
				"url":     "/dashboards/f/folder-ops",
				"updated": "2026-07-01T10:00:00Z",
			})
		case "/api/dashboards/uid/dash-checkout":
			writeJSON(w, map[string]any{
				"meta": map[string]any{
					"updated":     "2026-07-01T14:00:00Z",
					"folderUid":   "folder-ops",
					"folderTitle": "Operations",
					"url":         "/d/dash-checkout/checkout-overview",
				},
				"dashboard": map[string]any{
					"uid":   "dash-checkout",
					"title": "Checkout Overview",
					"tags":  []string{"checkout", "prod"},
					"panels": []map[string]any{
						{
							"id":   1,
							"type": "timeseries",
							"datasource": map[string]any{
								"uid":  "prom-main",
								"type": "prometheus",
							},
							"targets": []map[string]any{
								{
									"refId": "A",
									"expr":  `sum(rate(http_requests_total{namespace="prod",service="checkout"}[5m]))`,
								},
							},
						},
					},
				},
			})
		case "/api/v1/provisioning/alert-rules":
			writeJSON(w, []map[string]any{
				{
					"uid":          "rule-high-err",
					"title":        "High Error Rate",
					"ruleGroup":    "checkout-slo",
					"folderUID":    "folder-ops",
					"condition":    "B",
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
						"runbook_url": "https://runbooks.example.test/checkout-5xx",
					},
					"data": []map[string]any{
						{
							"refId":         "A",
							"datasourceUid": "prom-main",
							"model": map[string]any{
								"expr": `sum(rate(http_requests_total{namespace="prod",service="checkout",status=~"5.."}[5m]))`,
							},
						},
					},
				},
				{
					"uid":          "rule-legacy-slo",
					"title":        "Legacy SLO Rule",
					"ruleGroup":    "checkout-slo",
					"folderUID":    "folder-ops",
					"condition":    "A",
					"for":          "10m",
					"noDataState":  "OK",
					"execErrState": "Error",
					"updated":      "2026-06-01T00:00:00Z",
					"labels": map[string]any{
						"severity": "warning",
						"service":  "checkout",
					},
					"data": []map[string]any{
						{
							"refId":         "A",
							"datasourceUid": "prom-main",
							"model": map[string]any{
								"expr": `up{service="checkout"}`,
							},
						},
					},
				},
			})
		case "/api/v1/provisioning/contact-points":
			writeJSON(w, []map[string]any{
				{
					"uid":                   "cp-pd-1",
					"name":                  "payments-pagerduty",
					"type":                  "pagerduty",
					"disableResolveMessage": false,
					"updated":               "2026-07-01T12:00:00Z",
					"settings": map[string]any{
						"service":        "payments-api",
						"integrationKey": "placeholder-key-never-emitted",
					},
				},
				{
					"uid":                   "cp-slack-1",
					"name":                  "sre-slack",
					"type":                  "slack",
					"disableResolveMessage": true,
					"updated":               "2026-07-01T12:00:00Z",
					"settings": map[string]any{
						"recipient": "#sre-alerts",
						"url":       "https://hooks.example.test/services/placeholder",
					},
				},
			})
		case "/api/v1/provisioning/policies":
			writeJSON(w, map[string]any{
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
			writeJSON(w, []map[string]any{
				{
					"fingerprint":  "fp-alert-1",
					"startsAt":     "2026-07-01T15:50:00Z",
					"updatedAt":    "2026-07-01T15:59:00Z",
					"generatorURL": "https://grafana.example.test/alerting/grafana/rule-high-err/view?orgId=1",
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
						"runbook_url": "https://runbooks.example.test/checkout-5xx",
					},
				},
			})
		default:
			t.Errorf("unexpected Grafana request path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	})
}
