// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

type contactPointResource struct {
	UID                   string         `json:"uid"`
	Name                  string         `json:"name"`
	Type                  string         `json:"type"`
	Settings              map[string]any `json:"settings"`
	DisableResolveMessage *bool          `json:"disableResolveMessage"`
	Updated               string         `json:"updated"`
}

type notificationPolicyNode struct {
	Receiver       string                   `json:"receiver"`
	GroupBy        []string                 `json:"group_by"`
	ObjectMatchers [][]string               `json:"object_matchers"`
	Matchers       []string                 `json:"matchers"`
	Match          map[string]string        `json:"match"`
	MatchRE        map[string]string        `json:"match_re"`
	Continue       *bool                    `json:"continue"`
	Routes         []notificationPolicyNode `json:"routes"`
}

type alertmanagerAlertResource struct {
	Fingerprint  string            `json:"fingerprint"`
	StartsAt     string            `json:"startsAt"`
	UpdatedAt    string            `json:"updatedAt"`
	GeneratorURL string            `json:"generatorURL"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	Status       struct {
		State string `json:"state"`
	} `json:"status"`
}

func (c HTTPClient) collectContactPointsAndPolicies(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	var rawCPs []contactPointResource
	ok, err := c.doJSON(ctx, http.MethodGet, contactPointsEndpoint, nil, nil, &rawCPs, result, ResourceClassContactPoint, "")
	if err != nil {
		return err
	}
	if ok {
		result.Stats.PagesFetched++
		limit := normalizedResourceLimit(target.ResourceLimit)
		if len(rawCPs) > limit {
			result.Stats.Truncated = true
			result.Warnings = append(result.Warnings, Warning{
				ResourceClass: ResourceClassContactPoint,
				Reason:        WarningTruncated,
			})
			rawCPs = rawCPs[:limit]
		}
		for _, raw := range rawCPs {
			cp := normalizeContactPoint(raw)
			if cp.UID == "" {
				continue
			}
			if cp.Redacted {
				result.Stats.Redactions++
			}
			result.ContactPoints = append(result.ContactPoints, cp)
		}
	}
	if len(result.ContactPoints) == 0 {
		return nil
	}

	var policy notificationPolicyNode
	policyOK, err := c.doJSON(ctx, http.MethodGet, policiesEndpoint, nil, nil, &policy, result, ResourceClassContactPoint, "notification_policies")
	if err != nil {
		return err
	}
	if policyOK {
		result.Stats.PagesFetched++
		applyNotificationPolicies(&policy, result.ContactPoints)
	}
	return nil
}

func normalizeContactPoint(raw contactPointResource) ContactPoint {
	name := strings.TrimSpace(raw.Name)
	uid := firstNonBlank(raw.UID, name)
	integrationType := strings.ToLower(strings.TrimSpace(raw.Type))
	targetID, redacted := extractSafeContactTarget(integrationType, raw.Settings)
	return ContactPoint{
		UID:                   uid,
		Name:                  name,
		IntegrationType:       integrationType,
		TargetIdentifier:      targetID,
		DisableResolveMessage: raw.DisableResolveMessage,
		UpdatedAt:             parseGrafanaTime(raw.Updated),
		Redacted:              redacted,
	}
}

// extractSafeContactTarget reads ONLY explicitly allowlisted non-secret
// structural identifiers (such as PagerDuty service/component name or Slack
// channel name). It NEVER reads webhook URLs, integration keys, routing keys,
// tokens, passwords, auth headers, private emails, or phone numbers.
func extractSafeContactTarget(integrationType string, settings map[string]any) (string, bool) {
	if len(settings) == 0 {
		return "", false
	}
	redacted := false
	for k := range settings {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "url" || isSensitiveKey(lower) {
			redacted = true
			break
		}
	}

	var candidate string
	switch integrationType {
	case "pagerduty":
		candidate = firstSettingString(settings, "service", "component")
	case "slack":
		candidate = firstSettingString(settings, "recipient", "channel")
	case "opsgenie":
		candidate = firstSettingString(settings, "team")
	default:
		// email, webhook, teams, discord, telegram, sns, etc.: never expose
		// destination URLs, email addresses, or chat identifiers.
		return "", redacted
	}
	return sanitizeTargetIdentifier(candidate), redacted
}

func firstSettingString(settings map[string]any, keys ...string) string {
	for _, key := range keys {
		if val, ok := settings[key].(string); ok {
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func applyNotificationPolicies(root *notificationPolicyNode, contactPoints []ContactPoint) {
	if root == nil || len(contactPoints) == 0 {
		return
	}
	defaultReceiver := strings.TrimSpace(root.Receiver)
	routesByReceiver := map[string][]observabilityv1.NotificationRoute{}
	matchersByReceiver := map[string]map[string]string{}

	var walk func(node notificationPolicyNode, isRoot bool)
	walk = func(node notificationPolicyNode, isRoot bool) {
		receiver := strings.TrimSpace(node.Receiver)
		matchers, eqMatchers := collectPolicyMatchers(node)
		groupBy := normalizedStringSlice(node.GroupBy)
		if receiver != "" && (!isRoot || len(matchers) > 0) {
			if len(matchers) > 0 || len(groupBy) > 0 || node.Continue != nil {
				r := receiver
				routesByReceiver[receiver] = append(routesByReceiver[receiver], observabilityv1.NotificationRoute{
					Matchers: matchers,
					GroupBy:  groupBy,
					Continue: node.Continue,
					Receiver: &r,
				})
			}
			if len(eqMatchers) > 0 {
				if matchersByReceiver[receiver] == nil {
					matchersByReceiver[receiver] = map[string]string{}
				}
				for k, v := range eqMatchers {
					matchersByReceiver[receiver][k] = v
				}
			}
		}
		for _, child := range node.Routes {
			walk(child, false)
		}
	}
	walk(*root, true)

	for i := range contactPoints {
		cp := &contactPoints[i]
		if defaultReceiver != "" {
			isDef := cp.Name == defaultReceiver
			cp.IsDefault = &isDef
		}
		if routes := routesByReceiver[cp.Name]; len(routes) > 0 {
			cp.Routes = routes
		}
		if m := matchersByReceiver[cp.Name]; len(m) > 0 {
			cp.RouteMatchers = m
		}
	}
}

func collectPolicyMatchers(node notificationPolicyNode) ([]string, map[string]string) {
	matcherSet := map[string]struct{}{}
	eqMatchers := map[string]string{}

	addTriple := func(key, op, val string) {
		k := strings.TrimSpace(key)
		o := strings.TrimSpace(op)
		v := strings.TrimSpace(val)
		if k == "" || o == "" || v == "" || isSensitiveKey(k) || containsSecretText(v) {
			return
		}
		matcherSet[k+o+v] = struct{}{}
		if o == "=" {
			eqMatchers[k] = v
		}
	}

	for _, tuple := range node.ObjectMatchers {
		if len(tuple) == 3 {
			addTriple(tuple[0], tuple[1], tuple[2])
		}
	}
	for _, raw := range node.Matchers {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || isSensitiveMatcherExpr(trimmed) {
			continue
		}
		for _, op := range []string{"=~", "!~", "!=", "="} {
			if k, v, ok := strings.Cut(trimmed, op); ok {
				addTriple(k, op, v)
				break
			}
		}
	}
	for k, v := range node.Match {
		addTriple(k, "=", v)
	}
	for k, v := range node.MatchRE {
		addTriple(k, "=~", v)
	}

	matchers := sortedKeys(matcherSet, 0)
	if len(eqMatchers) == 0 {
		eqMatchers = nil
	}
	return matchers, eqMatchers
}

func (c HTTPClient) collectActiveAlerts(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	var rawAlerts []alertmanagerAlertResource
	ok, err := c.doJSON(ctx, http.MethodGet, activeAlertsEndpoint, nil, nil, &rawAlerts, result, ResourceClassActiveAlert, "")
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	limit := normalizedResourceLimit(target.ResourceLimit)
	if len(rawAlerts) > limit {
		result.Stats.Truncated = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassActiveAlert,
			Reason:        WarningTruncated,
		})
		rawAlerts = rawAlerts[:limit]
	}

	ruleByUID := make(map[string]AlertRule, len(result.Rules))
	for _, r := range result.Rules {
		if r.UID != "" {
			ruleByUID[r.UID] = r
		}
	}

	activeCounts := map[string]int{}
	ruleStates := map[string]string{}
	for _, raw := range rawAlerts {
		alert := normalizeActiveAlert(raw, ruleByUID, c.baseURL)
		if alert.UID == "" {
			continue
		}
		if alert.RuleUID != "" {
			switch alert.State {
			case "firing", "alerting":
				activeCounts[alert.RuleUID]++
				ruleStates[alert.RuleUID] = "firing"
			case "pending":
				activeCounts[alert.RuleUID]++
				if ruleStates[alert.RuleUID] == "" {
					ruleStates[alert.RuleUID] = "pending"
				}
			}
		}
		result.ActiveAlerts = append(result.ActiveAlerts, alert)
	}

	for i := range result.Rules {
		if count, ok := activeCounts[result.Rules[i].UID]; ok {
			cVal := count
			result.Rules[i].ActiveAlertCount = &cVal
			if count > 0 && result.Rules[i].State == "" {
				result.Rules[i].State = ruleStates[result.Rules[i].UID]
			}
		}
	}
	return nil
}

func normalizeActiveAlert(raw alertmanagerAlertResource, ruleByUID map[string]AlertRule, baseURL *url.URL) ActiveAlert {
	ruleUID := firstNonBlank(raw.Labels["__alert_rule_uid__"], ruleUIDFromGeneratorURL(raw.GeneratorURL))
	ruleName := firstNonBlank(raw.Labels["alertname"], raw.Labels["rulename"])
	groupName := firstNonBlank(raw.Labels["rule_group"], raw.Labels["grafana_folder"])
	if rule, ok := ruleByUID[ruleUID]; ok {
		if ruleName == "" {
			ruleName = rule.Title
		}
		if groupName == "" {
			groupName = rule.RuleGroup
		}
	}
	fp := strings.TrimSpace(raw.Fingerprint)
	uid := fp
	if uid == "" {
		uid = fallbackAlertUID(ruleUID, ruleName, raw.Labels)
	}
	return ActiveAlert{
		UID:                   uid,
		Fingerprint:           fp,
		RuleUID:               ruleUID,
		RuleName:              ruleName,
		GroupName:             groupName,
		State:                 normalizeAlertState(raw.Status.State),
		Severity:              strings.ToLower(strings.TrimSpace(raw.Labels["severity"])),
		Labels:                filterAllowlistedLabels(raw.Labels),
		Annotations:           filterAllowlistedAnnotations(raw.Annotations),
		ActiveAt:              parseGrafanaTime(raw.StartsAt),
		UpdatedAt:             parseGrafanaTime(raw.UpdatedAt),
		SanitizedGeneratorURL: sanitizeURLWithBase(raw.GeneratorURL, baseURL),
	}
}

func normalizeAlertState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "active", "firing":
		return "firing"
	case "unprocessed", "pending":
		return "pending"
	case "suppressed", "silenced", "inhibited":
		return "suppressed"
	case "alerting":
		return "alerting"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func ruleUIDFromGeneratorURL(rawURL string) string {
	clean := sanitizeURL(rawURL)
	if clean == "" {
		return ""
	}
	const marker = "/alerting/grafana/"
	idx := strings.Index(clean, marker)
	if idx < 0 {
		return ""
	}
	rest := clean[idx+len(marker):]
	uid, _, _ := strings.Cut(rest, "/")
	return strings.TrimSpace(uid)
}

func fallbackAlertUID(ruleUID, ruleName string, labels map[string]string) string {
	parts := make([]string, 0, len(labels)+2)
	if ruleUID != "" {
		parts = append(parts, "rule:"+ruleUID)
	}
	if ruleName != "" {
		parts = append(parts, "name:"+ruleName)
	}
	filtered := filterAllowlistedLabels(labels)
	keys := make([]string, 0, len(filtered))
	for k := range filtered {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		parts = append(parts, k+"="+filtered[k])
	}
	if len(parts) == 0 {
		return ""
	}
	return fingerprint(strings.Join(parts, "|"))
}
