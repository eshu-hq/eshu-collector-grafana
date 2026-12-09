// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"slices"
	"strings"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

var allowlistedReferencedLabels = map[string]struct{}{
	"app":        {},
	"deployment": {},
	"job":        {},
	"namespace":  {},
	"service":    {},
}

var promqlKeywords = map[string]struct{}{
	"and":          {},
	"atan2":        {},
	"avg":          {},
	"bool":         {},
	"bottomk":      {},
	"by":           {},
	"count":        {},
	"count_values": {},
	"false":        {},
	"group":        {},
	"group_left":   {},
	"group_right":  {},
	"ignoring":     {},
	"inf":          {},
	"limit_ratio":  {},
	"limitk":       {},
	"max":          {},
	"min":          {},
	"nan":          {},
	"offset":       {},
	"on":           {},
	"or":           {},
	"quantile":     {},
	"stddev":       {},
	"stdvar":       {},
	"sum":          {},
	"topk":         {},
	"true":         {},
	"unless":       {},
	"without":      {},
}

var promqlLabelListModifiers = map[string]struct{}{
	"by":          {},
	"without":     {},
	"on":          {},
	"ignoring":    {},
	"group_left":  {},
	"group_right": {},
}

func extractQuerySignals(expr string, metrics map[string]struct{}, labels map[string]map[string]struct{}) {
	extractMetricsFromQuery(expr, metrics)
	extractAllowlistedLabelsFromQuery(expr, labels)
}

func extractMetricsFromQuery(expr string, out map[string]struct{}) {
	n := len(expr)
	i := 0
	braceDepth := 0
	bracketDepth := 0
	skipNextParenGroup := false
	skipParenDepth := 0

	for i < n {
		ch := expr[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			i = skipQuoted(expr, i)
			continue
		}
		switch ch {
		case '{':
			braceDepth++
			i++
			continue
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
			i++
			continue
		case '[':
			bracketDepth++
			i++
			continue
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
			i++
			continue
		case '(':
			if skipNextParenGroup {
				skipNextParenGroup = false
				skipParenDepth = 1
				i++
				continue
			}
			if skipParenDepth > 0 {
				skipParenDepth++
			}
			i++
			continue
		case ')':
			if skipParenDepth > 0 {
				skipParenDepth--
			}
			i++
			continue
		case '$':
			i = skipTemplateVar(expr, i)
			continue
		}

		if braceDepth > 0 || bracketDepth > 0 || skipParenDepth > 0 {
			i++
			continue
		}
		if isMetricStartChar(ch) {
			start := i
			i++
			for i < n && isMetricIdentChar(expr[i]) {
				i++
			}
			ident := expr[start:i]
			lower := strings.ToLower(ident)
			if _, isMod := promqlLabelListModifiers[lower]; isMod {
				j := i
				for j < n && (expr[j] == ' ' || expr[j] == '\t' || expr[j] == '\n' || expr[j] == '\r') {
					j++
				}
				skipNextParenGroup = j < n && expr[j] == '('
				continue
			}
			if _, isKW := promqlKeywords[lower]; isKW {
				continue
			}
			j := i
			for j < n && (expr[j] == ' ' || expr[j] == '\t') {
				j++
			}
			if j < n && expr[j] == '(' {
				continue
			}
			if len(ident) >= 2 && !containsSecretText(ident) {
				out[ident] = struct{}{}
			}
			continue
		}
		if ch >= '0' && ch <= '9' {
			for i < n && (isMetricIdentChar(expr[i]) || expr[i] == '.') {
				i++
			}
			continue
		}
		i++
	}
}

func skipTemplateVar(expr string, start int) int {
	n := len(expr)
	i := start + 1
	if i < n && expr[i] == '{' {
		for i < n && expr[i] != '}' {
			i++
		}
		if i < n {
			i++
		}
		return i
	}
	for i < n && isMetricIdentChar(expr[i]) {
		i++
	}
	return i
}

func extractAllowlistedLabelsFromQuery(expr string, out map[string]map[string]struct{}) {
	n := len(expr)
	for i := 0; i < n; i++ {
		if expr[i] == '"' || expr[i] == '\'' || expr[i] == '`' {
			i = skipQuoted(expr, i) - 1
			continue
		}
		if expr[i] != '{' {
			continue
		}
		end := findMatchingBrace(expr, i)
		if end <= i {
			break
		}
		parseSelectorMatchers(expr[i+1:end], out)
		i = end
	}
}

func parseSelectorMatchers(selector string, out map[string]map[string]struct{}) {
	n := len(selector)
	i := 0
	for i < n {
		for i < n && (selector[i] == ' ' || selector[i] == '\t' || selector[i] == ',' || selector[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && isLabelChar(selector[i]) {
			i++
		}
		key := strings.ToLower(strings.TrimSpace(selector[keyStart:i]))
		for i < n && (selector[i] == ' ' || selector[i] == '\t') {
			i++
		}
		opStart := i
		for i < n && (selector[i] == '=' || selector[i] == '!' || selector[i] == '~') {
			i++
		}
		op := selector[opStart:i]
		for i < n && (selector[i] == ' ' || selector[i] == '\t') {
			i++
		}
		if i >= n || (selector[i] != '"' && selector[i] != '\'' && selector[i] != '`') {
			for i < n && selector[i] != ',' {
				i++
			}
			continue
		}
		quote := selector[i]
		valEnd := skipQuoted(selector, i)
		rawVal := ""
		if valEnd > i+1 {
			rawVal = selector[i+1 : valEnd-1]
		}
		if quote == '"' {
			rawVal = strings.ReplaceAll(rawVal, `\"`, `"`)
			rawVal = strings.ReplaceAll(rawVal, `\\`, `\`)
		}
		i = valEnd
		if _, allowed := allowlistedReferencedLabels[key]; !allowed {
			continue
		}
		recordAllowlistedLabelValues(key, op, rawVal, out)
	}
}

func recordAllowlistedLabelValues(key string, op string, rawVal string, out map[string]map[string]struct{}) {
	switch op {
	case "=":
		addCleanLabelValue(key, rawVal, out)
	case "=~":
		for _, part := range strings.Split(rawVal, "|") {
			if hasRegexMeta(part) {
				continue
			}
			addCleanLabelValue(key, part, out)
		}
	}
}

func addCleanLabelValue(key string, value string, out map[string]map[string]struct{}) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || strings.HasPrefix(trimmed, "$") || containsSecretText(trimmed) {
		return
	}
	if out[key] == nil {
		out[key] = make(map[string]struct{})
	}
	out[key][trimmed] = struct{}{}
}

func hasRegexMeta(value string) bool {
	return strings.ContainsAny(value, `.*+?[]()^$\{}`)
}

func buildLabelValueSets(labels map[string]map[string]struct{}) []observabilityv1.LabelValueSet {
	if len(labels) == 0 {
		return nil
	}
	names := make([]string, 0, len(labels))
	for name, vals := range labels {
		if len(vals) > 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	out := make([]observabilityv1.LabelValueSet, 0, len(names))
	for _, name := range names {
		out = append(out, observabilityv1.LabelValueSet{
			Name:   name,
			Values: sortedKeys(labels[name], maxLabelValuesPerName),
		})
	}
	return out
}

func skipQuoted(s string, start int) int {
	quote := s[start]
	i := start + 1
	for i < len(s) {
		if quote != '`' && s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == quote {
			return i + 1
		}
		i++
	}
	return len(s)
}

func findMatchingBrace(s string, start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\'' || s[i] == '`' {
			i = skipQuoted(s, i) - 1
			continue
		}
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isMetricStartChar(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || ch == ':'
}

func isMetricIdentChar(ch byte) bool {
	return isMetricStartChar(ch) || (ch >= '0' && ch <= '9')
}

func isLabelChar(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_'
}
