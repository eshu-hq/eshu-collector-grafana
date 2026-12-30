// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

const (
	defaultHTTPTimeout          = 30 * time.Second
	defaultResourceLimit        = 100
	maxSearchPageSize           = 500
	maxResourceLimit            = 10000
	defaultMaxSearchPages       = 10
	maxAllowedSearchPages       = 100
	defaultDashboardConcurrency = 5
	maxDashboardConcurrency     = 16
	maxHTTPRetries              = 2

	searchEndpoint        = "/api/search"
	datasourcesEndpoint   = "/api/datasources"
	alertRulesEndpoint    = "/api/v1/provisioning/alert-rules"
	contactPointsEndpoint = "/api/v1/provisioning/contact-points"
	policiesEndpoint      = "/api/v1/provisioning/policies"
	activeAlertsEndpoint  = "/api/alertmanager/grafana/api/v2/alerts"
	dashboardDetailPrefix = "/api/dashboards/uid/"
	folderDetailPrefix    = "/api/folders/"
	grafanaTimeLayoutNano = time.RFC3339Nano
)

// HTTPClient reads bounded Grafana metadata through read-only REST API calls.
type HTTPClient struct {
	baseURL    *url.URL
	token      string
	httpClient HTTPDoer
	now        func() time.Time
}

type searchResource struct {
	ID          int64    `json:"id"`
	UID         string   `json:"uid"`
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	FolderUID   string   `json:"folderUid"`
	FolderTitle string   `json:"folderTitle"`
	Tags        []string `json:"tags"`
	URL         string   `json:"url"`
	Updated     string   `json:"updated"`
}

// datasourceResource decodes only non-secret structural datasource fields;
// basicAuthPassword, password, secureJsonData, and auth headers are excluded
// by construction.
type datasourceResource struct {
	ID        int64  `json:"id"`
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	URL       string `json:"url"`
	Access    string `json:"access"`
	IsDefault bool   `json:"isDefault"`
}

// NewHTTPClient builds a bounded Grafana REST client. Credentials are checked
// only for local shape; the provider validates them on request.
func NewHTTPClient(config HTTPClientConfig) (HTTPClient, error) {
	base, err := transport.ParseBaseURL("grafana", config.BaseURL)
	if err != nil {
		return HTTPClient{}, err
	}
	// Credentials travel in request headers, so cleartext HTTP is allowed
	// only to a loopback host (a local test double or a sidecar proxy).
	if base.Scheme == "http" && !isLoopbackHost(base.Hostname()) {
		return HTTPClient{}, fmt.Errorf("grafana base_url must use https unless the host is loopback")
	}
	if strings.TrimSpace(config.Token) == "" {
		return HTTPClient{}, fmt.Errorf("grafana token is required")
	}
	client := config.Client
	if client == nil {
		// Refuse redirects so a provider response cannot forward the
		// Authorization bearer token to a host the operator did not
		// configure; a 3xx surfaces via handleStatus as an HTTPError.
		client = transport.NoRedirectHTTPClient(defaultHTTPTimeout)
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return HTTPClient{
		baseURL:    base,
		token:      strings.TrimSpace(config.Token),
		httpClient: client,
		now:        now,
	}, nil
}

func (c HTTPClient) nowTime() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func isLoopbackHost(host string) bool {
	if strings.ToLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CollectObservedMetadata fetches folders, dashboards (including bounded
// detail inspection), datasources, alert rules, contact points, notification
// policies, and firing alerts while strictly redacting credentials and
// notification secrets.
func (c HTTPClient) CollectObservedMetadata(ctx context.Context, target TargetConfig) (CollectionResult, error) {
	result := CollectionResult{ObservedAt: c.nowTime()}
	if err := c.collectSearchResources(ctx, target, &result); err != nil {
		return CollectionResult{}, err
	}
	if err := c.collectDatasources(ctx, target, &result); err != nil {
		return CollectionResult{}, err
	}
	if err := c.enrichResourceDetails(ctx, target, &result); err != nil {
		return CollectionResult{}, err
	}
	if err := c.collectAlertRules(ctx, target, &result); err != nil {
		return CollectionResult{}, err
	}
	if err := c.collectContactPointsAndPolicies(ctx, target, &result); err != nil {
		return CollectionResult{}, err
	}
	if err := c.collectActiveAlerts(ctx, target, &result); err != nil {
		return CollectionResult{}, err
	}
	result.Stats.Resources = len(result.Resources)
	result.Stats.Rules = len(result.Rules)
	result.Stats.ContactPoints = len(result.ContactPoints)
	result.Stats.ActiveAlerts = len(result.ActiveAlerts)
	result.Stats.Warnings = len(result.Warnings)
	return result, nil
}

func (c HTTPClient) collectSearchResources(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	limit := normalizedResourceLimit(target.ResourceLimit)
	perPage := min(limit, maxSearchPageSize)
	maxPages := normalizedMaxSearchPages(target.MaxSearchPages)
	seen := map[string]struct{}{}
	truncated := false
	for page := 1; page <= maxPages; page++ {
		query := url.Values{}
		query.Set("limit", strconv.Itoa(perPage))
		query.Set("page", strconv.Itoa(page))
		var response []searchResource
		ok, err := c.doJSON(ctx, http.MethodGet, searchEndpoint, query, nil, &response, result, ResourceClassDashboard, "")
		if err != nil || !ok {
			return err
		}
		result.Stats.PagesFetched++
		newDistinct := 0
		for _, raw := range response {
			resource, ok := normalizeSearchResource(raw, target, c.baseURL)
			if !ok {
				continue
			}
			key := resource.Class + ":" + resource.UID
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			newDistinct++
			if len(result.Resources) >= limit {
				truncated = true
				break
			}
			result.Resources = append(result.Resources, resource)
			if resource.URLRedacted {
				result.Stats.Redactions++
			}
		}
		if truncated {
			break
		}
		if len(response) < perPage {
			break
		}
		if newDistinct == 0 && len(result.Resources) >= limit {
			break
		}
		if page == maxPages {
			truncated = true
		}
	}
	if truncated {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassDashboard,
			Reason:        WarningTruncated,
		})
	}
	return nil
}

func (c HTTPClient) collectDatasources(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	var response []datasourceResource
	ok, err := c.doJSON(ctx, http.MethodGet, datasourcesEndpoint, nil, nil, &response, result, ResourceClassDatasource, "")
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	limit := normalizedResourceLimit(target.ResourceLimit)
	if len(response) > limit {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassDatasource,
			Reason:        WarningTruncated,
		})
		response = response[:limit]
	}
	for _, raw := range response {
		isDefault := raw.IsDefault
		rawURL := strings.TrimSpace(raw.URL)
		resource := Resource{
			Class:              ResourceClassDatasource,
			ID:                 raw.ID,
			UID:                strings.TrimSpace(raw.UID),
			Name:               strings.TrimSpace(raw.Name),
			DatasourceType:     strings.TrimSpace(raw.Type),
			Access:             strings.TrimSpace(raw.Access),
			IsDefault:          &isDefault,
			SanitizedURL:       sanitizeURL(rawURL),
			URLFingerprint:     fingerprint(rawURL),
			URLRedacted:        rawURL != "",
			DeclaredMatchState: declaredMatchState(target, firstNonBlank(raw.UID, raw.Name)),
		}
		if resource.UID == "" {
			resource.UID = resource.Name
		}
		result.Resources = append(result.Resources, resource)
		if resource.URLRedacted {
			result.Stats.Redactions++
		}
	}
	return nil
}

func (c HTTPClient) doJSON(
	ctx context.Context,
	method string,
	endpoint string,
	query url.Values,
	body any,
	out any,
	result *CollectionResult,
	resourceClass string,
	resourceID string,
) (bool, error) {
	if body != nil {
		return false, fmt.Errorf("grafana request body is not supported")
	}
	err := transport.DoJSON(ctx, transport.JSONRequest{
		Provider:   "grafana",
		Method:     method,
		BaseURL:    c.baseURL,
		Endpoint:   endpoint,
		Operation:  grafanaOperationForEndpoint(endpoint),
		Query:      query,
		Out:        out,
		Client:     c.httpClient,
		MaxRetries: maxHTTPRetries,
		Headers: func(req *http.Request) {
			req.Header.Set("Authorization", "Bearer "+c.token)
		},
		OnRetry: func(resp *http.Response, _ int) {
			result.Stats.Retries++
			if resp.StatusCode == http.StatusTooManyRequests {
				result.Stats.RateLimits++
			}
		},
		StatusError: func(resp *http.Response) error {
			ok, err := c.handleStatus(resp, result, resourceClass, resourceID)
			if err != nil {
				return err
			}
			if !ok {
				return transport.ErrStatusHandled
			}
			return nil
		},
	})
	if errors.Is(err, transport.ErrStatusHandled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// grafanaOperationForEndpoint maps a Grafana REST endpoint to its bounded
// failure operation token. An unknown endpoint keeps a blank token
// and claim handling falls back to its stage operation.
func grafanaOperationForEndpoint(endpoint string) string {
	switch {
	case endpoint == searchEndpoint:
		return "search_resources"
	case endpoint == datasourcesEndpoint:
		return "list_datasources"
	case endpoint == alertRulesEndpoint:
		return "list_alert_rules"
	case endpoint == contactPointsEndpoint:
		return "list_contact_points"
	case endpoint == policiesEndpoint:
		return "get_notification_policies"
	case endpoint == activeAlertsEndpoint:
		return "list_active_alerts"
	case strings.HasPrefix(endpoint, dashboardDetailPrefix):
		return "get_dashboard"
	case strings.HasPrefix(endpoint, folderDetailPrefix):
		return "get_folder"
	default:
		return ""
	}
}

func (c HTTPClient) handleStatus(resp *http.Response, result *CollectionResult, resourceClass string, resourceID string) (bool, error) {
	warning := Warning{
		ResourceClass: resourceClass,
		ResourceID:    strings.TrimSpace(resourceID),
		Reason:        WarningPartial,
	}
	switch resp.StatusCode {
	case http.StatusForbidden:
		warning.Reason = WarningPermissionHidden
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		warning.Reason = WarningUnsupported
	case http.StatusTooManyRequests:
		warning.Reason = WarningRateLimited
		result.Stats.RateLimits++
	default:
		return false, HTTPError{Provider: "grafana", StatusCode: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	result.Warnings = append(result.Warnings, warning)
	result.Stats.Partial = true
	return false, nil
}

func normalizeSearchResource(raw searchResource, target TargetConfig, baseURL *url.URL) (Resource, bool) {
	resourceClass := ""
	switch strings.TrimSpace(raw.Type) {
	case "dash-folder":
		resourceClass = ResourceClassFolder
	case "dash-db":
		resourceClass = ResourceClassDashboard
	default:
		return Resource{}, false
	}
	uid := strings.TrimSpace(raw.UID)
	if uid == "" {
		return Resource{}, false
	}
	rawURL := strings.TrimSpace(raw.URL)
	resource := Resource{
		Class:              resourceClass,
		ID:                 raw.ID,
		UID:                uid,
		Title:              strings.TrimSpace(raw.Title),
		FolderUID:          strings.TrimSpace(raw.FolderUID),
		FolderTitle:        strings.TrimSpace(raw.FolderTitle),
		Tags:               normalizedStringSlice(raw.Tags),
		SanitizedURL:       sanitizeURLWithBase(rawURL, baseURL),
		URLFingerprint:     fingerprint(rawURL),
		URLRedacted:        rawURL != "",
		UpdatedAt:          parseGrafanaTime(raw.Updated),
		DeclaredMatchState: declaredMatchState(target, uid),
	}
	if target.ObservedOnlyHint && resource.DeclaredMatchState != MatchStateMatchedDeclared {
		resource.ManuallyCreated = true
		resource.DriftReason = DriftReasonManualProviderResource
	}
	return resource, true
}

func declaredMatchState(target TargetConfig, uid string) string {
	if _, ok := target.DeclaredUIDs[strings.TrimSpace(uid)]; ok {
		return MatchStateMatchedDeclared
	}
	return MatchStateNotCompared
}

func normalizedResourceLimit(value int) int {
	switch {
	case value <= 0:
		return defaultResourceLimit
	case value > maxResourceLimit:
		return maxResourceLimit
	default:
		return value
	}
}

func normalizedMaxSearchPages(value int) int {
	switch {
	case value <= 0:
		return defaultMaxSearchPages
	case value > maxAllowedSearchPages:
		return maxAllowedSearchPages
	default:
		return value
	}
}

func normalizedDashboardConcurrency(value int) int {
	switch {
	case value <= 0:
		return defaultDashboardConcurrency
	case value > maxDashboardConcurrency:
		return maxDashboardConcurrency
	default:
		return value
	}
}

func parseGrafanaTime(value string) time.Time {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(grafanaTimeLayoutNano, trimmed)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func folderTitleIndex(resources []Resource) map[string]string {
	titles := make(map[string]string)
	for _, r := range resources {
		if r.Class == ResourceClassFolder && r.UID != "" && r.Title != "" {
			titles[r.UID] = r.Title
		}
	}
	return titles
}

func mergeTags(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	combined := make([]string, 0, len(a)+len(b))
	combined = append(combined, a...)
	combined = append(combined, b...)
	out := normalizedStringSlice(combined)
	slices.Sort(out)
	return out
}

func isStale(updatedAt time.Time, observedAt time.Time, staleAfter time.Duration) bool {
	if staleAfter <= 0 || updatedAt.IsZero() || observedAt.IsZero() {
		return false
	}
	return updatedAt.UTC().Before(observedAt.UTC().Add(-staleAfter))
}
