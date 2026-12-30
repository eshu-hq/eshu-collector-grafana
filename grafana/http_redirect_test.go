// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestDefaultHTTPClientDoesNotFollowRedirects proves the nil-injected
// (default) HTTP client refuses redirects, so a compromised or
// misconfigured Grafana endpoint cannot forward the collector's
// Authorization bearer token to a host the operator did not configure.
func TestDefaultHTTPClientDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			var targetRequests atomic.Int32
			var targetAuthHeaders atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetRequests.Add(1)
				if r.Header.Get("Authorization") != "" {
					targetAuthHeaders.Add(1)
				}
				writeJSON(t, w, []map[string]any{})
			}))
			defer target.Close()

			var redirectorRequests atomic.Int32
			var redirectorAuthHeaders atomic.Int32
			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redirectorRequests.Add(1)
				if r.Header.Get("Authorization") == "Bearer grafana-token" {
					redirectorAuthHeaders.Add(1)
				}
				w.Header().Set("Location", target.URL+r.URL.RequestURI())
				w.WriteHeader(status)
			}))
			defer redirector.Close()

			// Client is deliberately nil: this exercises the default
			// client NewHTTPClient constructs for production callers.
			client, err := NewHTTPClient(HTTPClientConfig{
				BaseURL: redirector.URL,
				Token:   "grafana-token",
			})
			if err != nil {
				t.Fatalf("NewHTTPClient() error = %v, want nil", err)
			}

			_, err = client.CollectObservedMetadata(context.Background(), TargetConfig{
				Provider:      ProviderGrafana,
				ScopeID:       "grafana:instance:prod",
				InstanceID:    "grafana-prod",
				BaseURL:       redirector.URL,
				Token:         "grafana-token",
				ResourceLimit: 50,
			})
			if err == nil {
				t.Fatal("CollectObservedMetadata() error = nil, want redirect surfaced as an error")
			}
			if got := redirectorRequests.Load(); got == 0 {
				t.Fatal("redirector received 0 requests, want the configured host to be contacted")
			}
			if got := redirectorAuthHeaders.Load(); got == 0 {
				t.Fatal("redirector received 0 Authorization headers, want bearer token sent to configured host")
			}
			if got := targetRequests.Load(); got != 0 {
				t.Fatalf("redirect target received %d requests, want 0 (redirect must not be followed)", got)
			}
			if got := targetAuthHeaders.Load(); got != 0 {
				t.Fatalf("redirect target received %d Authorization headers, want 0", got)
			}
		})
	}
}
