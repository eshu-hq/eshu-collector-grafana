// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"slices"
	"strings"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

const (
	maxExtractedMetrics   = 100
	maxExtractedQueries   = 50
	maxLabelValuesPerName = 50
)

type datasourceCatalog struct {
	byUID  map[string]Resource
	byName map[string]Resource
}

func newDatasourceCatalog(resources []Resource) datasourceCatalog {
	cat := datasourceCatalog{
		byUID:  make(map[string]Resource),
		byName: make(map[string]Resource),
	}
	for _, r := range resources {
		if r.Class != ResourceClassDatasource {
			continue
		}
		if uid := strings.TrimSpace(r.UID); uid != "" {
			cat.byUID[uid] = r
		}
		if name := strings.TrimSpace(r.Name); name != "" {
			cat.byName[strings.ToLower(name)] = r
		}
	}
	return cat
}

type dashboardPanel struct {
	Type       string           `json:"type"`
	Datasource any              `json:"datasource"`
	Targets    []map[string]any `json:"targets"`
	Panels     []dashboardPanel `json:"panels"`
}

type dashboardExtraction struct {
	PanelCount        int
	DatasourceUIDs    []string
	DatasourceNames   []string
	DatasourceTypes   []string
	ReferencedMetrics []string
	ReferencedQueries []string
	ReferencedLabels  []observabilityv1.LabelValueSet
}

func extractDashboardDetails(panels []dashboardPanel, catalog datasourceCatalog) dashboardExtraction {
	dsUIDs := map[string]struct{}{}
	dsNames := map[string]struct{}{}
	dsTypes := map[string]struct{}{}
	metrics := map[string]struct{}{}
	queries := map[string]struct{}{}
	labels := map[string]map[string]struct{}{}
	panelCount := 0

	var walk func(items []dashboardPanel)
	walk = func(items []dashboardPanel) {
		for _, panel := range items {
			if !strings.EqualFold(strings.TrimSpace(panel.Type), "row") {
				panelCount++
			}
			recordDatasourceRef(panel.Datasource, catalog, dsUIDs, dsNames, dsTypes)
			for _, target := range panel.Targets {
				if rawDS, ok := target["datasource"]; ok {
					recordDatasourceRef(rawDS, catalog, dsUIDs, dsNames, dsTypes)
				}
				for _, field := range []string{"expr", "query"} {
					rawExpr, ok := target[field].(string)
					if !ok || strings.TrimSpace(rawExpr) == "" {
						continue
					}
					cleanExpr := sanitizeQuery(rawExpr)
					if cleanExpr == "" {
						continue
					}
					queries[cleanExpr] = struct{}{}
					extractQuerySignals(cleanExpr, metrics, labels)
				}
			}
			if len(panel.Panels) > 0 {
				walk(panel.Panels)
			}
		}
	}
	walk(panels)

	return dashboardExtraction{
		PanelCount:        panelCount,
		DatasourceUIDs:    sortedKeys(dsUIDs, 0),
		DatasourceNames:   sortedKeys(dsNames, 0),
		DatasourceTypes:   sortedKeys(dsTypes, 0),
		ReferencedMetrics: sortedKeys(metrics, maxExtractedMetrics),
		ReferencedQueries: sortedKeys(queries, maxExtractedQueries),
		ReferencedLabels:  buildLabelValueSets(labels),
	}
}

func recordDatasourceRef(
	raw any,
	catalog datasourceCatalog,
	uids map[string]struct{},
	names map[string]struct{},
	types map[string]struct{},
) {
	uid, dsType := parseDatasourceRef(raw)
	if isIgnoredDatasourceRef(uid) {
		uid = ""
	}
	if dsType != "" && !isIgnoredDatasourceType(dsType) {
		types[dsType] = struct{}{}
	}
	if uid == "" {
		return
	}
	if ds, ok := catalog.byUID[uid]; ok {
		uids[ds.UID] = struct{}{}
		if ds.Name != "" {
			names[ds.Name] = struct{}{}
		}
		if ds.DatasourceType != "" {
			types[ds.DatasourceType] = struct{}{}
		}
		return
	}
	if ds, ok := catalog.byName[strings.ToLower(uid)]; ok {
		if ds.UID != "" {
			uids[ds.UID] = struct{}{}
		}
		if ds.Name != "" {
			names[ds.Name] = struct{}{}
		}
		if ds.DatasourceType != "" {
			types[ds.DatasourceType] = struct{}{}
		}
		return
	}
	uids[uid] = struct{}{}
}

func parseDatasourceRef(raw any) (uid string, dsType string) {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v), ""
	case map[string]any:
		if u, ok := v["uid"].(string); ok {
			uid = strings.TrimSpace(u)
		}
		if t, ok := v["type"].(string); ok {
			dsType = strings.TrimSpace(t)
		}
		return uid, dsType
	default:
		return "", ""
	}
}

func isIgnoredDatasourceRef(ref string) bool {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || strings.HasPrefix(trimmed, "$") {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "__expr__", "-100", "grafana", "-- grafana --", "-- mixed --", "-- dashboard --":
		return true
	default:
		return false
	}
}

func isIgnoredDatasourceType(dsType string) bool {
	switch strings.ToLower(strings.TrimSpace(dsType)) {
	case "", "__expr__", "datasource", "grafana":
		return true
	default:
		return false
	}
}

func sortedKeys(set map[string]struct{}, limit int) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
