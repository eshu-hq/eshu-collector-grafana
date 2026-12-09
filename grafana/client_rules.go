// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

type alertRuleResource struct {
	UID                     string            `json:"uid"`
	Title                   string            `json:"title"`
	RuleGroup               string            `json:"ruleGroup"`
	FolderUID               string            `json:"folderUID"`
	Condition               string            `json:"condition"`
	Data                    []alertRuleQuery  `json:"data"`
	Updated                 string            `json:"updated"`
	For                     string            `json:"for"`
	NoDataState             string            `json:"noDataState"`
	ExecErrState            string            `json:"execErrState"`
	Labels                  map[string]string `json:"labels"`
	Annotations             map[string]string `json:"annotations"`
	ContactPoint            string            `json:"contactPoint"`
	NotificationURL         string            `json:"notification"`
	DatasourceUID           string            `json:"datasourceUid"`
	NotificationSettingsURL string            `json:"notificationUrl"`
}

type alertRuleQuery struct {
	RefID         string         `json:"refId"`
	DatasourceUID string         `json:"datasourceUid"`
	Model         map[string]any `json:"model"`
}

func (c HTTPClient) collectAlertRules(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	var response []alertRuleResource
	ok, err := c.doJSON(ctx, http.MethodGet, alertRulesEndpoint, nil, nil, &response, result, ResourceClassAlertRule, "")
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	limit := normalizedResourceLimit(target.ResourceLimit)
	if len(response) > limit {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassAlertRule,
			Reason:        WarningTruncated,
		})
		response = response[:limit]
	}
	folderTitles := folderTitleIndex(result.Resources)
	for _, raw := range response {
		uid := strings.TrimSpace(raw.UID)
		folderUID := strings.TrimSpace(raw.FolderUID)
		dsUIDs := collectRuleDatasourceUIDs(raw)
		expr, refMetrics, refLabels := extractRuleQuerySignals(raw.Data, raw.Labels)
		primaryDS := firstNonBlank(raw.DatasourceUID, datasourceUID(raw.Data))
		if isIgnoredDatasourceRef(primaryDS) {
			primaryDS = ""
		}
		if primaryDS == "" && len(dsUIDs) > 0 {
			primaryDS = dsUIDs[0]
		}
		ruleURL := ""
		if uid != "" {
			ruleURL = sanitizeURLWithBase("/alerting/grafana/"+url.PathEscape(uid)+"/view", c.baseURL)
		}
		rule := AlertRule{
			UID:                     uid,
			Title:                   strings.TrimSpace(raw.Title),
			RuleGroup:               strings.TrimSpace(raw.RuleGroup),
			FolderUID:               folderUID,
			FolderTitle:             folderTitles[folderUID],
			Condition:               strings.TrimSpace(raw.Condition),
			Expression:              expr,
			UpdatedAt:               parseGrafanaTime(raw.Updated),
			For:                     strings.TrimSpace(raw.For),
			NoDataState:             strings.TrimSpace(raw.NoDataState),
			ExecErrState:            strings.TrimSpace(raw.ExecErrState),
			DatasourceUID:           primaryDS,
			DatasourceUIDs:          dsUIDs,
			Labels:                  filterAllowlistedLabels(raw.Labels),
			Annotations:             filterAllowlistedAnnotations(raw.Annotations),
			ReferencedMetrics:       refMetrics,
			ReferencedLabels:        refLabels,
			SanitizedURL:            ruleURL,
			QueryModelRedacted:      queryModelPresent(raw.Data),
			ContactPointRedacted:    strings.TrimSpace(raw.ContactPoint) != "",
			NotificationURLRedacted: strings.TrimSpace(firstNonBlank(raw.NotificationURL, raw.NotificationSettingsURL)) != "",
			DeclaredMatchState:      declaredMatchState(target, raw.UID),
		}
		if isStale(rule.UpdatedAt, result.ObservedAt, target.StaleAfter) {
			rule.FreshnessState = FreshnessStale
			rule.Outcome = OutcomeStale
			result.Warnings = append(result.Warnings, Warning{
				ResourceClass: ResourceClassAlertRule,
				ResourceID:    rule.UID,
				Reason:        WarningStale,
			})
		}
		result.Rules = append(result.Rules, rule)
		if rule.QueryModelRedacted {
			result.Stats.Redactions++
		}
		if rule.ContactPointRedacted {
			result.Stats.Redactions++
		}
		if rule.NotificationURLRedacted {
			result.Stats.Redactions++
		}
	}
	return nil
}

func queryModelPresent(values []alertRuleQuery) bool {
	for _, value := range values {
		if len(value.Model) > 0 {
			return true
		}
	}
	return false
}

func datasourceUID(values []alertRuleQuery) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value.DatasourceUID); trimmed != "" && !isIgnoredDatasourceRef(trimmed) {
			return trimmed
		}
	}
	return ""
}

func collectRuleDatasourceUIDs(raw alertRuleResource) []string {
	set := map[string]struct{}{}
	if uid := strings.TrimSpace(raw.DatasourceUID); !isIgnoredDatasourceRef(uid) {
		set[uid] = struct{}{}
	}
	for _, q := range raw.Data {
		if uid := strings.TrimSpace(q.DatasourceUID); !isIgnoredDatasourceRef(uid) {
			set[uid] = struct{}{}
		}
		if q.Model != nil {
			if refUID, _ := parseDatasourceRef(q.Model["datasource"]); !isIgnoredDatasourceRef(refUID) {
				set[refUID] = struct{}{}
			}
		}
	}
	return sortedKeys(set, 0)
}
