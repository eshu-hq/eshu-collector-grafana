// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// fingerprintVersion namespaces the fingerprint input so a change to the
// covered field set can never collide with an older digest.
const fingerprintVersion = "eshu.grafana.target_config.fingerprint.v1"

// targetFingerprintInput is the closed, non-secret view of one target that
// shapes the emitted evidence. It never carries the token or raw URL
// userinfo, query, or fragment.
type targetFingerprintInput struct {
	Version              string   `json:"version"`
	CollectorInstanceID  string   `json:"collector_instance_id"`
	Provider             string   `json:"provider"`
	ScopeID              string   `json:"scope_id"`
	InstanceID           string   `json:"instance_id"`
	SanitizedBaseURL     string   `json:"sanitized_base_url"`
	ResourceLimit        int      `json:"resource_limit"`
	MaxSearchPages       int      `json:"max_search_pages"`
	DashboardConcurrency int      `json:"dashboard_concurrency"`
	StaleAfter           string   `json:"stale_after"`
	DeclaredUIDs         []string `json:"declared_uids"`
	ObservedOnlyHint     bool     `json:"observed_only_hint"`
}

// TargetConfigFingerprint returns the lowercase SHA-256 hex digest of the
// effective non-secret configuration of one target plus the collector
// instance it is bound to. It is the host scope cursor's config guard: any
// change to the fingerprinted inputs invalidates a stored cursor so the next
// claim runs a full collection.
//
// The Token, URL userinfo, query string, and fragment are never covered, so
// credential rotation does not force a full collection and no secret can
// reach cursor metadata.
func TargetConfigFingerprint(target TargetConfig, collectorInstanceID string) string {
	declared := make([]string, 0, len(target.DeclaredUIDs))
	for uid := range target.DeclaredUIDs {
		declared = append(declared, uid)
	}
	slices.Sort(declared)
	encoded, err := json.Marshal(targetFingerprintInput{
		Version:              fingerprintVersion,
		CollectorInstanceID:  strings.TrimSpace(collectorInstanceID),
		Provider:             strings.TrimSpace(target.Provider),
		ScopeID:              strings.TrimSpace(target.ScopeID),
		InstanceID:           strings.TrimSpace(target.InstanceID),
		SanitizedBaseURL:     strings.TrimRight(sanitizeURL(target.BaseURL), "/"),
		ResourceLimit:        target.ResourceLimit,
		MaxSearchPages:       target.MaxSearchPages,
		DashboardConcurrency: target.DashboardConcurrency,
		StaleAfter:           target.StaleAfter.String(),
		DeclaredUIDs:         declared,
		ObservedOnlyHint:     target.ObservedOnlyHint,
	})
	if err != nil {
		// Unreachable for this closed struct; an empty fingerprint never
		// satisfies the cursor guard, so the claim stays a full collection.
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}
