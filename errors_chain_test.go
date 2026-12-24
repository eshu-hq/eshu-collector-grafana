// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestParseRequestDecodeErrorKeepsCauseWithoutQuotingInput proves the decode
// failure stays redacted in its message while errors.As still reaches the
// decoder's typed error.
func TestParseRequestDecodeErrorKeepsCauseWithoutQuotingInput(t *testing.T) {
	t.Parallel()

	_, err := ParseRequest(strings.NewReader(`{"protocol_version": }`))
	if err == nil {
		t.Fatal("ParseRequest(syntax error) = nil, want an error")
	}
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		t.Fatalf("errors.As(%v, *json.SyntaxError) = false, want the decoder cause", err)
	}
	if !strings.HasPrefix(err.Error(), "decode request: invalid JSON at offset") {
		t.Fatalf("error = %q, want the redacted decode reason", err)
	}
}

// TestParseSettingsErrorsKeepCauses proves config failures wrap their causes:
// a malformed config keeps the decoder error and a bad stale_after keeps the
// duration parse error, both behind the configError type.
func TestParseSettingsErrorsKeepCauses(t *testing.T) {
	t.Parallel()

	_, err := ParseSettings(map[string]any{"targets": "oops"}, "", testEnv)
	var cfgErr configError
	if !errors.As(err, &cfgErr) {
		t.Fatalf("errors.As(%v, configError) = false", err)
	}
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Fatalf("errors.As(%v, *json.UnmarshalTypeError) = false, want the decoder cause", err)
	}

	cfg := testConfig()
	cfg["targets"].([]any)[0].(map[string]any)["stale_after"] = "nope"
	_, err = ParseSettings(cfg, "", testEnv)
	if err == nil || !strings.Contains(err.Error(), `invalid stale_after "nope"`) {
		t.Fatalf("ParseSettings(bad stale_after) = %v, want the stale_after message", err)
	}
	if errors.Unwrap(errors.Unwrap(err)) == nil {
		t.Fatalf("stale_after error %v lost its duration parse cause", err)
	}
}
