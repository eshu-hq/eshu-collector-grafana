// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func fingerprintTarget() TargetConfig {
	return TargetConfig{
		Provider:             ProviderGrafana,
		ScopeID:              "grafana:prod",
		InstanceID:           "prod",
		BaseURL:              "https://grafana.example.test",
		Token:                "super-secret-token",
		ResourceLimit:        100,
		MaxSearchPages:       3,
		DashboardConcurrency: 2,
		StaleAfter:           time.Hour,
		Enabled:              true,
		DeclaredUIDs:         map[string]struct{}{"a": {}, "b": {}},
	}
}

func TestTargetConfigFingerprintIsSHA256HexAndStable(t *testing.T) {
	t.Parallel()

	got := TargetConfigFingerprint(fingerprintTarget(), "collector-grafana")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(got) {
		t.Fatalf("fingerprint = %q, want 64 lowercase hex chars", got)
	}
	if again := TargetConfigFingerprint(fingerprintTarget(), "collector-grafana"); again != got {
		t.Fatalf("fingerprint unstable: %q vs %q", again, got)
	}
}

// TestTargetConfigFingerprintNeverCoversSecrets proves tokens and URL
// userinfo, query, and fragment cannot influence or leak through the
// fingerprint: changing them keeps the digest identical.
func TestTargetConfigFingerprintNeverCoversSecrets(t *testing.T) {
	t.Parallel()

	base := TargetConfigFingerprint(fingerprintTarget(), "collector-grafana")
	rotated := fingerprintTarget()
	rotated.Token = "a-completely-different-token"
	if got := TargetConfigFingerprint(rotated, "collector-grafana"); got != base {
		t.Fatal("rotating the token changed the fingerprint; credentials must not be covered")
	}
	withUserinfo := fingerprintTarget()
	withUserinfo.BaseURL = "https://admin:hunter2@grafana.example.test/?api_key=zzz#frag"
	got := TargetConfigFingerprint(withUserinfo, "collector-grafana")
	if got != base {
		t.Fatal("URL userinfo/query/fragment changed the fingerprint; only the sanitized URL may be covered")
	}
	if strings.Contains(got, "hunter2") {
		t.Fatal("fingerprint leaks URL userinfo")
	}
}

func TestTargetConfigFingerprintCoversEffectiveConfig(t *testing.T) {
	t.Parallel()

	base := TargetConfigFingerprint(fingerprintTarget(), "collector-grafana")
	mutations := map[string]func(*TargetConfig){
		"scope id":    func(c *TargetConfig) { c.ScopeID = "grafana:other" },
		"instance id": func(c *TargetConfig) { c.InstanceID = "other" },
		"base url":    func(c *TargetConfig) { c.BaseURL = "https://other.example.test" },
		"limit":       func(c *TargetConfig) { c.ResourceLimit = 5 },
		"pages":       func(c *TargetConfig) { c.MaxSearchPages = 9 },
		"concurrency": func(c *TargetConfig) { c.DashboardConcurrency = 7 },
		"stale after": func(c *TargetConfig) { c.StaleAfter = 2 * time.Hour },
		"declared":    func(c *TargetConfig) { c.DeclaredUIDs = map[string]struct{}{"a": {}} },
		"observed":    func(c *TargetConfig) { c.ObservedOnlyHint = true },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := fingerprintTarget()
			mutate(&target)
			if got := TargetConfigFingerprint(target, "collector-grafana"); got == base {
				t.Fatalf("changing %s kept the fingerprint; it must be covered", name)
			}
		})
	}
	if got := TargetConfigFingerprint(fingerprintTarget(), "other-collector"); got == base {
		t.Fatal("changing the collector instance kept the fingerprint")
	}
}

func TestTargetConfigFingerprintIgnoresDeclaredUIDOrder(t *testing.T) {
	t.Parallel()

	one := fingerprintTarget()
	one.DeclaredUIDs = map[string]struct{}{"x": {}, "y": {}, "z": {}}
	two := fingerprintTarget()
	two.DeclaredUIDs = map[string]struct{}{"z": {}, "y": {}, "x": {}}
	if TargetConfigFingerprint(one, "c") != TargetConfigFingerprint(two, "c") {
		t.Fatal("declared UID map order changed the fingerprint")
	}
}
