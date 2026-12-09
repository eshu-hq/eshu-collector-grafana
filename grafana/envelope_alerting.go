// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

// NewContactPointEnvelope converts one bounded Grafana notification contact
// point into an observability.contact_point fact. Secret fields (webhook URLs,
// routing keys, integration keys, tokens, passwords, private emails) are never
// emitted.
func NewContactPointEnvelope(ctx EnvelopeContext, cp ContactPoint) (collector.Fact, error) {
	if err := validateEnvelopeContext(ctx); err != nil {
		return collector.Fact{}, err
	}
	uid := firstNonBlank(cp.UID, cp.Name)
	if uid == "" {
		return collector.Fact{}, fmt.Errorf("grafana contact point uid must not be blank")
	}
	observedAt := normalizedObservedAt(ctx.ObservedAt).Format(time.RFC3339Nano)
	payload, err := factschema.EncodeObservabilityContactPoint(observabilityv1.ContactPoint{
		SourceInstanceID:      ctx.SourceInstanceID,
		ContactPointUID:       uid,
		Provider:              stringPtr(ProviderGrafana),
		Name:                  optionalStringPtr(cp.Name),
		IntegrationType:       optionalStringPtr(cp.IntegrationType),
		TargetIdentifier:      optionalStringPtr(sanitizeTargetIdentifier(cp.TargetIdentifier)),
		RouteMatchers:         sanitizeRouteMatchers(cp.RouteMatchers),
		Routes:                sanitizeNotificationRoutes(cp.Routes),
		IsDefault:             cp.IsDefault,
		DisableResolveMessage: cp.DisableResolveMessage,
		UpdatedAt:             optionalTimePtr(cp.UpdatedAt),
		ObservedAt:            stringPtr(observedAt),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	addEnvelopeContextPayload(payload, ctx)
	if cp.Redacted {
		payload["contact_settings_redacted"] = true
	}
	setRedactionState(payload)
	stableKey := stableFactKey(KindContactPoint, ctx.GenerationID, map[string]any{
		"source_instance_id": ctx.SourceInstanceID,
		"scope_id":           ctx.ScopeID,
		"contact_point_uid":  uid,
	})
	return observabilityFact(ctx, KindContactPoint, stableKey, payload, uid), nil
}

// NewActiveAlertEnvelope converts one bounded live Grafana active alert into an
// observability.active_alert fact.
func NewActiveAlertEnvelope(ctx EnvelopeContext, alert ActiveAlert) (collector.Fact, error) {
	if err := validateEnvelopeContext(ctx); err != nil {
		return collector.Fact{}, err
	}
	uid := firstNonBlank(alert.UID, alert.Fingerprint)
	if uid == "" {
		return collector.Fact{}, fmt.Errorf("grafana active alert uid must not be blank")
	}
	observedAt := normalizedObservedAt(ctx.ObservedAt).Format(time.RFC3339Nano)
	payload, err := factschema.EncodeObservabilityActiveAlert(observabilityv1.ActiveAlert{
		SourceInstanceID:      ctx.SourceInstanceID,
		AlertUID:              uid,
		Provider:              stringPtr(ProviderGrafana),
		Fingerprint:           optionalStringPtr(alert.Fingerprint),
		RuleUID:               optionalStringPtr(alert.RuleUID),
		RuleName:              optionalStringPtr(alert.RuleName),
		GroupName:             optionalStringPtr(alert.GroupName),
		State:                 optionalStringPtr(alert.State),
		Severity:              optionalStringPtr(alert.Severity),
		Labels:                filterAllowlistedLabels(alert.Labels),
		Annotations:           filterAllowlistedAnnotations(alert.Annotations),
		ActiveAt:              optionalTimePtr(alert.ActiveAt),
		UpdatedAt:             optionalTimePtr(alert.UpdatedAt),
		SanitizedGeneratorURL: optionalStringPtr(sanitizeURL(alert.SanitizedGeneratorURL)),
		Value:                 optionalStringPtr(sanitizeAnnotationText(alert.Value, maxValueLength)),
		ObservedAt:            stringPtr(observedAt),
	})
	if err != nil {
		return collector.Fact{}, err
	}
	addEnvelopeContextPayload(payload, ctx)
	setRedactionState(payload)
	stableKey := stableFactKey(KindActiveAlert, ctx.GenerationID, map[string]any{
		"source_instance_id": ctx.SourceInstanceID,
		"scope_id":           ctx.ScopeID,
		"alert_uid":          uid,
	})
	return observabilityFact(ctx, KindActiveAlert, stableKey, payload, uid), nil
}

func sanitizeTargetIdentifier(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "@") || strings.ContainsAny(trimmed, "\r\n") {
		return ""
	}
	if containsSecretText(trimmed) {
		return ""
	}
	if len(trimmed) > maxValueLength {
		return strings.TrimSpace(truncateUTF8(trimmed, maxValueLength))
	}
	return trimmed
}

func sanitizeRouteMatchers(matchers map[string]string) map[string]string {
	if len(matchers) == 0 {
		return nil
	}
	out := make(map[string]string, len(matchers))
	for k, v := range matchers {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "" || val == "" || isSensitiveKey(key) || containsSecretText(val) {
			continue
		}
		out[key] = val
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeNotificationRoutes(routes []observabilityv1.NotificationRoute) []observabilityv1.NotificationRoute {
	if len(routes) == 0 {
		return nil
	}
	out := make([]observabilityv1.NotificationRoute, 0, len(routes))
	for _, r := range routes {
		cleanMatchers := make([]string, 0, len(r.Matchers))
		for _, m := range r.Matchers {
			trimmed := strings.TrimSpace(m)
			if trimmed == "" || isSensitiveMatcherExpr(trimmed) {
				continue
			}
			cleanMatchers = append(cleanMatchers, trimmed)
		}
		cleanGroupBy := normalizedStringSlice(r.GroupBy)
		var receiver *string
		if r.Receiver != nil {
			receiver = optionalStringPtr(*r.Receiver)
		}
		if len(cleanMatchers) == 0 && len(cleanGroupBy) == 0 && receiver == nil && r.Continue == nil {
			continue
		}
		out = append(out, observabilityv1.NotificationRoute{
			Matchers: cleanMatchers,
			GroupBy:  cleanGroupBy,
			Continue: r.Continue,
			Receiver: receiver,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isSensitiveMatcherExpr(expr string) bool {
	if containsSecretText(expr) {
		return true
	}
	for _, op := range []string{"=~", "!~", "!=", "="} {
		if key, _, ok := strings.Cut(expr, op); ok {
			return isSensitiveKey(key)
		}
	}
	return false
}
