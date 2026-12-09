// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

type dashboardDetailResponse struct {
	Meta struct {
		Updated     string `json:"updated"`
		Created     string `json:"created"`
		FolderUID   string `json:"folderUid"`
		FolderTitle string `json:"folderTitle"`
		URL         string `json:"url"`
	} `json:"meta"`
	Dashboard struct {
		UID    string           `json:"uid"`
		Title  string           `json:"title"`
		Tags   []string         `json:"tags"`
		Panels []dashboardPanel `json:"panels"`
	} `json:"dashboard"`
}

type folderDetailResponse struct {
	UID     string `json:"uid"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Updated string `json:"updated"`
	Created string `json:"created"`
}

type detailSlotResult struct {
	resourceIndex int
	localResult   CollectionResult
	dashboardResp *dashboardDetailResponse
	folderResp    *folderDetailResponse
	err           error
}

// enrichResourceDetails fetches /api/dashboards/uid/{uid} for every dashboard
// and /api/folders/{uid} for folders missing updated_at using a bounded worker
// pool. Each worker writes only into its own slot and results are merged
// deterministically on the calling goroutine.
func (c HTTPClient) enrichResourceDetails(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	var jobs []int
	for i := range result.Resources {
		res := &result.Resources[i]
		switch res.Class {
		case ResourceClassDashboard:
			if res.UID != "" {
				jobs = append(jobs, i)
			}
		case ResourceClassFolder:
			if res.UID != "" && res.UpdatedAt.IsZero() {
				jobs = append(jobs, i)
			}
		}
	}
	if len(jobs) == 0 {
		applyFolderTitlesAndStaleness(result, target)
		return nil
	}

	concurrency := min(normalizedDashboardConcurrency(target.DashboardConcurrency), len(jobs))
	slots := make([]detailSlotResult, len(jobs))
	workCh := make(chan int, len(jobs))
	for slotIdx := range jobs {
		workCh <- slotIdx
	}
	close(workCh)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		errMu   sync.Mutex
		rootErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if rootErr == nil || (ctx.Err() == nil && errors.Is(rootErr, context.Canceled) && !errors.Is(err, context.Canceled)) {
			rootErr = err
		}
		errMu.Unlock()
		cancel()
	}

	var wg sync.WaitGroup
	wg.Add(concurrency)
	for range concurrency {
		go func() {
			defer wg.Done()
			for slotIdx := range workCh {
				resIdx := jobs[slotIdx]
				res := result.Resources[resIdx]
				slot := detailSlotResult{resourceIndex: resIdx}
				if err := runCtx.Err(); err != nil {
					slot.err = err
					slots[slotIdx] = slot
					continue
				}
				if res.Class == ResourceClassDashboard {
					var resp dashboardDetailResponse
					endpoint := dashboardDetailPrefix + url.PathEscape(res.UID)
					ok, err := c.doJSON(runCtx, http.MethodGet, endpoint, nil, nil, &resp, &slot.localResult, ResourceClassDashboard, res.UID)
					if err != nil {
						slot.err = err
						slots[slotIdx] = slot
						recordErr(err)
						continue
					}
					if ok {
						slot.localResult.Stats.PagesFetched++
						slot.dashboardResp = &resp
					}
				} else if res.Class == ResourceClassFolder {
					var resp folderDetailResponse
					endpoint := folderDetailPrefix + url.PathEscape(res.UID)
					ok, err := c.doJSON(runCtx, http.MethodGet, endpoint, nil, nil, &resp, &slot.localResult, ResourceClassFolder, res.UID)
					if err != nil {
						slot.err = err
						slots[slotIdx] = slot
						recordErr(err)
						continue
					}
					if ok {
						slot.localResult.Stats.PagesFetched++
						slot.folderResp = &resp
					}
				}
				slots[slotIdx] = slot
			}
		}()
	}
	wg.Wait()

	if rootErr != nil {
		return rootErr
	}

	catalog := newDatasourceCatalog(result.Resources)
	for _, slot := range slots {
		if slot.err != nil {
			return slot.err
		}
		result.Stats.PagesFetched += slot.localResult.Stats.PagesFetched
		result.Stats.Retries += slot.localResult.Stats.Retries
		result.Stats.RateLimits += slot.localResult.Stats.RateLimits
		if slot.localResult.Stats.Partial {
			result.Stats.Partial = true
		}
		result.Warnings = append(result.Warnings, slot.localResult.Warnings...)

		res := &result.Resources[slot.resourceIndex]
		if slot.dashboardResp != nil {
			applyDashboardDetail(res, slot.dashboardResp, catalog, c.baseURL)
		}
		if slot.folderResp != nil {
			applyFolderDetail(res, slot.folderResp, c.baseURL)
		}
	}

	applyFolderTitlesAndStaleness(result, target)
	return nil
}

func applyDashboardDetail(res *Resource, detail *dashboardDetailResponse, catalog datasourceCatalog, baseURL *url.URL) {
	if title := strings.TrimSpace(detail.Dashboard.Title); title != "" && res.Title == "" {
		res.Title = title
	}
	if folderUID := strings.TrimSpace(detail.Meta.FolderUID); folderUID != "" && res.FolderUID == "" {
		res.FolderUID = folderUID
	}
	if folderTitle := strings.TrimSpace(detail.Meta.FolderTitle); folderTitle != "" {
		res.FolderTitle = folderTitle
	}
	if updated := parseGrafanaTime(firstNonBlank(detail.Meta.Updated, detail.Meta.Created)); !updated.IsZero() {
		res.UpdatedAt = updated
	}
	if metaURL := strings.TrimSpace(detail.Meta.URL); metaURL != "" && res.SanitizedURL == "" {
		res.SanitizedURL = sanitizeURLWithBase(metaURL, baseURL)
		res.URLFingerprint = firstNonBlank(res.URLFingerprint, fingerprint(metaURL))
		res.URLRedacted = true
	}
	res.Tags = mergeTags(res.Tags, detail.Dashboard.Tags)

	extracted := extractDashboardDetails(detail.Dashboard.Panels, catalog)
	panelCount := extracted.PanelCount
	res.PanelCount = &panelCount
	res.DatasourceUIDs = extracted.DatasourceUIDs
	res.DatasourceNames = extracted.DatasourceNames
	res.DatasourceTypes = extracted.DatasourceTypes
	res.ReferencedMetrics = extracted.ReferencedMetrics
	res.ReferencedQueries = extracted.ReferencedQueries
	res.ReferencedLabels = extracted.ReferencedLabels
}

func applyFolderDetail(res *Resource, detail *folderDetailResponse, baseURL *url.URL) {
	if title := strings.TrimSpace(detail.Title); title != "" && res.Title == "" {
		res.Title = title
	}
	if updated := parseGrafanaTime(firstNonBlank(detail.Updated, detail.Created)); !updated.IsZero() {
		res.UpdatedAt = updated
	}
	if rawURL := strings.TrimSpace(detail.URL); rawURL != "" && res.SanitizedURL == "" {
		res.SanitizedURL = sanitizeURLWithBase(rawURL, baseURL)
		res.URLFingerprint = firstNonBlank(res.URLFingerprint, fingerprint(rawURL))
		res.URLRedacted = true
	}
}

func applyFolderTitlesAndStaleness(result *CollectionResult, target TargetConfig) {
	folderTitles := folderTitleIndex(result.Resources)
	for i := range result.Resources {
		res := &result.Resources[i]
		if res.Class == ResourceClassDashboard && res.FolderTitle == "" && res.FolderUID != "" {
			if title, ok := folderTitles[res.FolderUID]; ok {
				res.FolderTitle = title
			}
		}
		if (res.Class == ResourceClassDashboard || res.Class == ResourceClassFolder) &&
			isStale(res.UpdatedAt, result.ObservedAt, target.StaleAfter) {
			res.FreshnessState = FreshnessStale
			res.Outcome = OutcomeStale
			result.Warnings = append(result.Warnings, Warning{
				ResourceClass: res.Class,
				ResourceID:    res.UID,
				Reason:        WarningStale,
			})
		}
	}
}

func extractRuleQuerySignals(queries []alertRuleQuery, ruleLabels map[string]string) (string, []string, []observabilityv1.LabelValueSet) {
	metrics := map[string]struct{}{}
	labels := map[string]map[string]struct{}{}
	primaryExpr := ""

	for _, q := range queries {
		if len(q.Model) == 0 || isIgnoredRuleQuery(q) {
			continue
		}
		for _, field := range []string{"expr", "query"} {
			rawExpr, ok := q.Model[field].(string)
			if !ok || strings.TrimSpace(rawExpr) == "" {
				continue
			}
			clean := sanitizeQuery(rawExpr)
			if clean == "" {
				continue
			}
			if primaryExpr == "" {
				primaryExpr = clean
			}
			extractQuerySignals(clean, metrics, labels)
		}
	}
	for k, v := range ruleLabels {
		key := strings.ToLower(strings.TrimSpace(k))
		if _, allowed := allowlistedReferencedLabels[key]; allowed {
			addCleanLabelValue(key, v, labels)
		}
	}
	return primaryExpr, sortedKeys(metrics, maxExtractedMetrics), buildLabelValueSets(labels)
}

func isIgnoredRuleQuery(q alertRuleQuery) bool {
	if dsUID := strings.TrimSpace(q.DatasourceUID); dsUID != "" && isIgnoredDatasourceRef(dsUID) {
		return true
	}
	if rawDS, ok := q.Model["datasource"]; ok && rawDS != nil {
		refUID, dsType := parseDatasourceRef(rawDS)
		if (refUID != "" && isIgnoredDatasourceRef(refUID)) || (dsType != "" && isIgnoredDatasourceType(dsType)) {
			return true
		}
	}
	return false
}
