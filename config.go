// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

// activationTargetJSON is the operator shape for one Grafana target.
// Secrets travel by env reference, never inline.
type activationTargetJSON struct {
	Provider             string   `json:"provider"`
	ScopeID              string   `json:"scope_id"`
	InstanceID           string   `json:"instance_id"`
	BaseURL              string   `json:"base_url"`
	TokenEnv             string   `json:"token_env"`
	ResourceLimit        int      `json:"resource_limit"`
	MaxSearchPages       int      `json:"max_search_pages"`
	DashboardConcurrency int      `json:"dashboard_concurrency"`
	StaleAfter           string   `json:"stale_after"`
	Enabled              *bool    `json:"enabled"`
	DeclaredUIDs         []string `json:"declared_uids"`
	ObservedOnlyHint     bool     `json:"observed_only_hint"`
}

// ErrScopeNotConfigured reports that a claim names a scope not present in the
// enabled activation targets.
var ErrScopeNotConfigured = errors.New("is not configured")

// Settings is the validated per-claim configuration.
type Settings struct {
	Targets []grafana.TargetConfig
}

// ParseSettings validates the activation config for the claimed scope.
// getenv resolves credential environment variables the config names.
// Unknown keys fail closed so a misspelled limit cannot be silently
// ignored. The top-level provider/scope_id envelope keys are the one
// exception: every activation carries them (the host addresses the claim
// by scope), so they are accepted and the per-target claim-scope check
// below stays the gate.
//
// The host may inject a "host_scope_cursor" key. It is
// stripped before strict decoding so the unknown-key rule still applies to
// every other key, and a valid, malformed, or oversized cursor never fails the
// claim: a malformed one is ignored and the claim stays a full collection.
func ParseSettings(raw map[string]any, claimScopeID string, getenv func(string) string) (Settings, error) {
	settings, _, err := parseSettings(raw, claimScopeID, getenv)
	return settings, err
}

// parseSettings is ParseSettings plus the host cursor state extracted from the
// stripped host_scope_cursor key.
func parseSettings(raw map[string]any, claimScopeID string, getenv func(string) string) (Settings, hostCursor, error) {
	state, found, raw, invalidReason := scopecursor.ExtractFromConfig(raw)
	settings, err := decodeSettings(raw, claimScopeID, getenv)
	return settings, hostCursor{state: state, found: found, invalidReason: invalidReason}, err
}

func decodeSettings(raw map[string]any, claimScopeID string, getenv func(string) string) (Settings, error) {
	var decoded struct {
		Provider string                 `json:"provider"`
		ScopeID  string                 `json:"scope_id"`
		Targets  []activationTargetJSON `json:"targets"`
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return Settings{}, configErrorf("grafana collector config is not JSON serializable")
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return Settings{}, configWrap(decodeFailure("decode grafana collector config", err))
	}
	if len(decoded.Targets) == 0 {
		return Settings{}, configErrorf("grafana collector requires at least one target")
	}
	targets := make([]grafana.TargetConfig, 0, len(decoded.Targets))
	seen := map[string]struct{}{}
	for i, item := range decoded.Targets {
		mapped, err := mapActivationTarget(item, getenv)
		if err != nil {
			return Settings{}, configErrorf("targets[%d]: %w", i, err)
		}
		// Mirror NewClaimedSource: disabled targets are dropped before
		// client construction, so a disabled scope is never contacted and
		// its claim fails like an unconfigured scope.
		if !mapped.Enabled {
			continue
		}
		if _, dup := seen[mapped.ScopeID]; dup {
			return Settings{}, configErrorf("duplicate grafana target scope_id %q", mapped.ScopeID)
		}
		seen[mapped.ScopeID] = struct{}{}
		targets = append(targets, mapped)
	}
	if len(targets) == 0 {
		return Settings{}, configErrorf("grafana collector requires at least one enabled target")
	}
	if strings.TrimSpace(claimScopeID) != "" {
		found := false
		for _, target := range targets {
			if target.ScopeID == strings.TrimSpace(claimScopeID) {
				found = true
				break
			}
		}
		if !found {
			return Settings{}, configErrorf("claim scope %q %w", strings.TrimSpace(claimScopeID), ErrScopeNotConfigured)
		}
	}
	return Settings{Targets: targets}, nil
}

func mapActivationTarget(item activationTargetJSON, getenv func(string) string) (grafana.TargetConfig, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	staleAfter, err := parseOptionalDuration(item.StaleAfter)
	if err != nil {
		return grafana.TargetConfig{}, err
	}
	enabled := true
	if item.Enabled != nil {
		enabled = *item.Enabled
	}
	declared := make(map[string]struct{}, len(item.DeclaredUIDs))
	for _, uid := range item.DeclaredUIDs {
		if trimmed := strings.TrimSpace(uid); trimmed != "" {
			declared[trimmed] = struct{}{}
		}
	}
	return grafana.TargetConfig{
		Provider:             strings.TrimSpace(item.Provider),
		ScopeID:              strings.TrimSpace(item.ScopeID),
		InstanceID:           strings.TrimSpace(item.InstanceID),
		BaseURL:              strings.TrimSpace(item.BaseURL),
		Token:                getenv(strings.TrimSpace(item.TokenEnv)),
		ResourceLimit:        item.ResourceLimit,
		MaxSearchPages:       item.MaxSearchPages,
		DashboardConcurrency: item.DashboardConcurrency,
		StaleAfter:           staleAfter,
		Enabled:              enabled,
		DeclaredUIDs:         declared,
		ObservedOnlyHint:     item.ObservedOnlyHint,
	}, nil
}

// parseOptionalDuration parses an optional duration string; empty means no
// freshness bound.
func parseOptionalDuration(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, configWrap(redactedError{msg: fmt.Sprintf("invalid stale_after %q", raw), err: err})
	}
	return duration, nil
}

// configError is an activation config failure. It keeps the underlying cause
// on the chain so errors.Is and errors.As see through it.
type configError struct{ err error }

// Error renders the operator-facing activation config message.
func (e configError) Error() string { return "invalid grafana activation config: " + e.err.Error() }

// Unwrap returns the underlying cause.
func (e configError) Unwrap() error { return e.err }

// configErrorf builds a configError from a format that may use %w.
func configErrorf(format string, args ...any) configError {
	return configError{err: fmt.Errorf(format, args...)}
}

// configWrap wraps an existing cause as a configError without rewording it.
func configWrap(err error) configError { return configError{err: err} }
