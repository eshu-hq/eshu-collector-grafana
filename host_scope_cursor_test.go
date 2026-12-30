// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/scopecursor"

	"github.com/eshu-hq/eshu-collector-grafana/grafana"
)

// hostCursorCases are the host_scope_cursor values the host may inject. None of
// them matches a stored guard, so every one must leave the result byte-identical
// to a request with no cursor at all (the cursor only ever changes the result
// when it proves the content unchanged; see cursor_test.go).
func hostCursorCases() map[string]struct {
	value      any
	wantReason string
} {
	return map[string]struct {
		value      any
		wantReason string
	}{
		"valid": {value: map[string]any{
			"cursor_value": "opaque-cursor",
			"etag":         "etag-1",
			"serial":       "42",
			"watermark_at": "2026-11-01T11:00:00Z",
			"metadata":     map[string]any{"config_fingerprint": "abc", "digest_version": "1"},
			"cas_version":  float64(3),
			"updated_at":   "2026-11-01T11:30:00Z",
		}},
		"null":          {value: nil},
		"not object":    {value: "just-a-string", wantReason: scopecursor.InvalidReasonNotObject},
		"unknown field": {value: map[string]any{"bogus": true}, wantReason: scopecursor.InvalidReasonDecodeFailed},
		"oversized": {
			value:      map[string]any{"cursor_value": strings.Repeat("x", 64<<10)},
			wantReason: scopecursor.InvalidReasonBoundsExceeded,
		},
		"bad timestamp": {
			value:      map[string]any{"watermark_at": "not-a-time"},
			wantReason: scopecursor.InvalidReasonInvalidTime,
		},
	}
}

// handleJSON runs one claim and returns the exact bytes the command would
// write to stdout for the result.
func handleJSON(t *testing.T, config map[string]any, stderr *bytes.Buffer) []byte {
	t.Helper()
	handler := Handler{
		Getenv: testEnv,
		Now:    func() time.Time { return time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) },
		NewClient: func(grafana.TargetConfig) (grafana.EvidenceClient, error) {
			return stubEvidenceClient{result: stubSnapshot()}, nil
		},
	}
	if stderr != nil {
		handler.Logger = slog.New(slog.NewJSONHandler(stderr, nil))
	}
	result := handler.Handle(context.Background(), Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config:          config,
		Grant:           testGrant(),
	})
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("json.Marshal(result) error = %v", err)
	}
	return encoded
}

// TestHandleToleratesNonMatchingHostScopeCursorWithByteIdenticalOutput keeps
// the Release T golden diff under Release E: any host_scope_cursor value
// within the 1 MiB stdin request cap that does not prove the content
// unchanged, valid or not, yields a non-terminal Handle result byte-identical
// to the no-cursor request. Handle discards the cursor update, so the result
// bytes never carry a "cursor" field.
func TestHandleToleratesNonMatchingHostScopeCursorWithByteIdenticalOutput(t *testing.T) {
	t.Parallel()

	baseline := handleJSON(t, testConfig(), nil)
	var decoded sdk.Result
	if err := json.Unmarshal(baseline, &decoded); err != nil {
		t.Fatalf("decode baseline: %v", err)
	}
	if decoded.State == sdk.ResultTerminal || len(decoded.Facts) == 0 {
		t.Fatalf("baseline state = %q facts = %d, want a collected result", decoded.State, len(decoded.Facts))
	}
	for name, tc := range hostCursorCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := testConfig()
			config["host_scope_cursor"] = tc.value
			var stderr bytes.Buffer
			got := handleJSON(t, config, &stderr)
			if !bytes.Equal(got, baseline) {
				t.Fatalf("output differs from the no-cursor baseline:\n got: %s\nwant: %s", got, baseline)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(got, &top); err != nil {
				t.Fatalf("decode output: %v", err)
			}
			if _, present := top["cursor"]; present {
				t.Fatal(`output carries a top-level "cursor" field, want none`)
			}
			if strings.Contains(stderr.String(), "xxxx") {
				t.Fatalf("stderr echoes cursor bytes: %q", stderr.String())
			}
			var cursorLines []string
			var cursorRecords []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
				if line == "" {
					continue
				}
				var record map[string]any
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatalf("stderr line %q is not JSON: %v", line, err)
				}
				if record["event"] == "scope_cursor" {
					cursorLines = append(cursorLines, line)
					cursorRecords = append(cursorRecords, record)
				}
			}
			if tc.wantReason == "" {
				// A usable (or null) cursor is a guard miss here: at most one
				// bounded "miss" diagnostic, never an ignored_invalid.
				if len(cursorRecords) > 1 || (len(cursorRecords) == 1 && cursorRecords[0]["cursor_decision"] != "miss") {
					t.Fatalf("stderr scope_cursor records = %v, want at most one miss diagnostic for a usable or absent cursor", cursorRecords)
				}
				return
			}
			if len(cursorRecords) != 1 {
				t.Fatalf("stderr scope_cursor records = %v, want exactly one diagnostic line", cursorRecords)
			}
			record := cursorRecords[0]
			if record["event"] != "scope_cursor" || record["cursor_decision"] != "ignored_invalid" || record["reason"] != tc.wantReason {
				t.Fatalf("stderr record = %v, want ignored_invalid/%s", record, tc.wantReason)
			}
			if len(cursorLines[0]) > 256 {
				t.Fatalf("stderr line is not bounded (len %d): %s", len(cursorLines[0]), cursorLines[0])
			}
		})
	}
}

// TestParseSettingsStripsHostScopeCursor proves the key is removed before
// strict decoding, without mutating the caller's config, so the unknown-key
// fail-closed rule still applies to every other key.
func TestParseSettingsStripsHostScopeCursor(t *testing.T) {
	t.Parallel()

	config := testConfig()
	config["host_scope_cursor"] = map[string]any{"cursor_value": "v"}
	settings, err := ParseSettings(config, "grafana:prod", testEnv)
	if err != nil {
		t.Fatalf("ParseSettings(with host_scope_cursor) error = %v, want nil", err)
	}
	if len(settings.Targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(settings.Targets))
	}
	if _, ok := config["host_scope_cursor"]; !ok {
		t.Fatal("ParseSettings mutated the caller's config")
	}
	config["bogus_key"] = true
	if _, err := ParseSettings(config, "grafana:prod", testEnv); err == nil {
		t.Fatal("ParseSettings(cursor + unknown key) error = nil, want the unknown key to still fail")
	}
}
