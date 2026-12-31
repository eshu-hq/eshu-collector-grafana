// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector/redact"
	"github.com/eshu-hq/eshu-sdk/collector/urlredact"
)

const (
	maxQueryLength      = 512
	maxAnnotationLength = 512
	maxValueLength      = 128
)

var (
	emailPattern          = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	embeddedURLPattern    = regexp.MustCompile(`https?://[^\s"'<>]+`)
	sensitiveValuePattern = regexp.MustCompile(`(?i)(bearer\s+\S+|authorization\s*:|((password|passwd|secret|token|api[_-]?key|routing[_-]?key|integration[_-]?key|service[_-]?key|auth[_-]?token)\s*[:=]\s*\S+))`)
)

var allowlistedRuleLabels = map[string]struct{}{
	"alertname":      {},
	"app":            {},
	"cluster":        {},
	"component":      {},
	"deployment":     {},
	"env":            {},
	"environment":    {},
	"grafana_folder": {},
	"instance":       {},
	"job":            {},
	"namespace":      {},
	"region":         {},
	"service":        {},
	"severity":       {},
	"team":           {},
	"tier":           {},
}

var sensitiveKeyTokens = []string{
	"secret",
	"password",
	"passwd",
	"token",
	"api_key",
	"apikey",
	"routing_key",
	"routingkey",
	"integration_key",
	"integrationkey",
	"service_key",
	"servicekey",
	"authorization",
	"credential",
	"private_key",
	"bearer",
	"cookie",
	"webhook",
	"email",
	"phone",
	"sms",
	"addresses",
}

// fingerprint delegates to the collector SDK redact package so the
// byte-stable sha256 digest for legacy compatibility fields stays defined
// in exactly one place. Blank input yields "" in both implementations.
func fingerprint(value string) string {
	return redact.Fingerprint(value)
}

func setFingerprint(payload map[string]any, field string, value string) {
	if value = strings.TrimSpace(value); value != "" {
		payload[field+"_present"] = true
		payload[field+"_fingerprint"] = fingerprint(value)
	}
}

func setURLRedaction(payload map[string]any, rawURL string, urlFingerprint string, redacted bool) {
	fp := strings.TrimSpace(urlFingerprint)
	if fp == "" {
		fp = fingerprint(rawURL)
	}
	present := fp != "" || strings.TrimSpace(rawURL) != ""
	if !present && !redacted {
		return
	}
	payload["url_present"] = present
	if fp != "" {
		payload["url_fingerprint"] = fp
	}
	payload["url_redacted"] = true
}

func setRedactionState(payload map[string]any) {
	for key, value := range payload {
		if strings.HasSuffix(key, "_redacted") && value == true {
			payload["redaction_state"] = "applied"
			return
		}
		if strings.HasSuffix(key, "_fingerprint") {
			payload["redaction_state"] = "applied"
			return
		}
	}
	payload["redaction_state"] = "none"
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// sanitizeURL strips credentials (userinfo), query strings, and fragments via
// urlredact.SanitizeURL and enforces Grafana's stricter scheme allowlist and
// full query-string removal.
func sanitizeURL(raw string) string {
	return sanitizeURLWithBase(raw, nil)
}

// sanitizeURLWithBase delegates base credential and fragment redaction to
// urlredact.SanitizeURL, resolves a relative path against base (when provided),
// rejects unsafe schemes, and strips all remaining query parameters.
func sanitizeURLWithBase(raw string, base *url.URL) string {
	sanitized := urlredact.SanitizeURL(raw)
	if sanitized == "" {
		return ""
	}
	parsed, err := url.Parse(sanitized)
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "", "http", "https":
	default:
		return ""
	}
	if parsed.Scheme == "" && parsed.Host == "" && base != nil {
		cleanBase := *base
		cleanBase.User = nil
		cleanBase.RawQuery = ""
		cleanBase.ForceQuery = false
		cleanBase.Fragment = ""
		cleanBase.RawFragment = ""
		parsed = cleanBase.ResolveReference(parsed)
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	parsed.Opaque = ""
	return parsed.String()
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, token := range sensitiveKeyTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func containsSecretText(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}
	if sensitiveValuePattern.MatchString(trimmed) {
		return true
	}
	if emailPattern.MatchString(trimmed) {
		return true
	}
	for _, rawURL := range embeddedURLPattern.FindAllString(trimmed, -1) {
		if parsed, err := url.Parse(rawURL); err == nil && (parsed.User != nil || parsed.RawQuery != "") {
			return true
		}
	}
	return false
}

// sanitizeQuery strips PromQL/LogQL inline comments, normalizes whitespace,
// drops queries containing embedded secrets or credentials, and bounds length.
func sanitizeQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := stripQueryComments(trimmed)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return ""
	}
	if containsSecretText(cleaned) {
		return ""
	}
	if len(cleaned) > maxQueryLength {
		cleaned = strings.TrimSpace(truncateUTF8(cleaned, maxQueryLength))
	}
	return cleaned
}

// stripQueryComments removes `#` comments outside quoted strings.
func stripQueryComments(expr string) string {
	var b strings.Builder
	b.Grow(len(expr))
	var quote byte
	escaped := false
	inComment := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if inComment {
			if ch == '\n' {
				inComment = false
				b.WriteByte(' ')
			}
			continue
		}
		if quote != 0 {
			b.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' && quote != '`' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'', '`':
			quote = ch
			b.WriteByte(ch)
		case '#':
			inComment = true
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func sanitizeAnnotationText(raw string, maxLen int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	normalized := embeddedURLPattern.ReplaceAllStringFunc(trimmed, func(u string) string {
		if clean := sanitizeURL(u); clean != "" {
			return clean
		}
		return ""
	})
	normalized = strings.Join(strings.Fields(normalized), " ")
	if normalized == "" || containsSecretText(normalized) {
		return ""
	}
	if maxLen > 0 && len(normalized) > maxLen {
		normalized = strings.TrimSpace(truncateUTF8(normalized, maxLen))
	}
	return normalized
}

// truncateUTF8 shortens s to at most maxBytes bytes without splitting a
// multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		cut = i
	}
	return s[:cut]
}

func filterAllowlistedLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}
	out := make(map[string]string)
	for key, val := range labels {
		k := strings.TrimSpace(key)
		v := strings.TrimSpace(val)
		if k == "" || v == "" {
			continue
		}
		if _, ok := allowlistedRuleLabels[strings.ToLower(k)]; !ok {
			continue
		}
		if containsSecretText(v) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterAllowlistedAnnotations(annotations map[string]string) map[string]string {
	if len(annotations) == 0 {
		return nil
	}
	out := make(map[string]string)
	for key, val := range annotations {
		k := strings.ToLower(strings.TrimSpace(key))
		switch k {
		case "summary", "description":
			if clean := sanitizeAnnotationText(val, maxAnnotationLength); clean != "" {
				out[k] = clean
			}
		case "runbook_url", "dashboard_url":
			if clean := sanitizeURL(val); clean != "" {
				out[k] = clean
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
