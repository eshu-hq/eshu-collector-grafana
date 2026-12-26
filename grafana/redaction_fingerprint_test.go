// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package grafana

import (
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector/redact"
)

// TestFingerprintDelegatesToSDKRedact pins the delegation contract: the
// local helper must return exactly what collector/redact.Fingerprint
// returns, stay byte-stable for legacy golden digests, and map every
// blank input to "".
func TestFingerprintDelegatesToSDKRedact(t *testing.T) {
	t.Parallel()

	for _, blank := range []string{"", " ", "   ", "\t\n "} {
		if got := fingerprint(blank); got != "" {
			t.Errorf("fingerprint(%q) = %q, want blank", blank, got)
		}
		if got := redact.Fingerprint(blank); got != "" {
			t.Errorf("redact.Fingerprint(%q) = %q, want blank", blank, got)
		}
	}

	const wantGolden = "sha256:41b87cc3c00fad40685e1cb80f6e9ccb628c1d2fbce0d74e6c4879ed9785debe"
	if got := fingerprint("Checkout overview"); got != wantGolden {
		t.Errorf("fingerprint(title) = %q, want golden %q", got, wantGolden)
	}
	if got := fingerprint("  Checkout overview  "); got != wantGolden {
		t.Errorf("fingerprint(padded title) = %q, want golden %q", got, wantGolden)
	}

	for _, value := range []string{"Checkout overview", "https://grafana.example.test/d/x", "rule-1|HighErr|service=api"} {
		if got, want := fingerprint(value), redact.Fingerprint(value); got != want {
			t.Errorf("fingerprint(%q) = %q, want SDK %q", value, got, want)
		}
	}
}
