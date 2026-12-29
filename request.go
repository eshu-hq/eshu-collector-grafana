// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package collector

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/stdio"

	"github.com/eshu-hq/eshu-collector-grafana/grant"
)

// MaxRequestBytes caps the stdin request document. The host sends one claim
// plus the activation config (no grant), which is far smaller than this.
const MaxRequestBytes = 1 << 20

// MaxResultBytes caps the stdout result document (including the trailing
// newline). Telemetry is dropped before facts are ever truncated.
const MaxResultBytes int64 = 4 << 20

// Bounded reason codes for operational and request failures. These are the
// only reason tokens callers may log on stderr; raw error strings never reach
// stderr because they can echo untrusted stdin, URLs, or credentials.
const (
	ReasonInvalidJSON          = "invalid_json"
	ReasonOversizeRequest      = "oversize_request"
	ReasonUnsupportedProtocol  = "unsupported_protocol"
	ReasonInvalidClaim         = "invalid_claim"
	ReasonInvalidOTLPConfig    = "invalid_otlp_config"
	ReasonTelemetryCollectFail = "telemetry_collect_failed"
	ReasonTelemetryInvalid     = "telemetry_invalid"
	ReasonWriteResultFailed    = "write_result_failed"
	ReasonSeedFailed           = "seed_failed"
)

var (
	errInvalidJSON         = errors.New(ReasonInvalidJSON)
	errOversizeRequest     = errors.New(ReasonOversizeRequest)
	errUnsupportedProtocol = errors.New(ReasonUnsupportedProtocol)
	errInvalidClaim        = errors.New(ReasonInvalidClaim)
)

// RequestErrorReason maps a ParseRequest error onto a closed bounded reason
// code safe to log. Unknown errors map to invalid_json.
func RequestErrorReason(err error) string {
	switch {
	case errors.Is(err, errOversizeRequest):
		return ReasonOversizeRequest
	case errors.Is(err, errUnsupportedProtocol):
		return ReasonUnsupportedProtocol
	case errors.Is(err, errInvalidClaim):
		return ReasonInvalidClaim
	default:
		return ReasonInvalidJSON
	}
}

// Request is the bounded JSON document the extension host writes to stdin.
// It carries one claim and the activation config together because this
// satellite keeps no grant registry of its own. The host request carries no
// grant field: host-side admission already allowed the claim, so an absent
// grant proceeds and only a delivered-but-unusable grant fails closed.
type Request struct {
	ProtocolVersion string         `json:"protocol_version"`
	Claim           sdk.Claim      `json:"claim"`
	Contract        sdk.Contract   `json:"contract"`
	Config          map[string]any `json:"config,omitempty"`
	Grant           grant.Grant    `json:"grant,omitempty"`
	// TraceContext carries optional W3C Trace Context headers from the host
	// span. The command passes it to eshu-sdk/otel BootstrapCollector, which
	// falls back to TRACEPARENT/TRACESTATE environment variables when absent.
	TraceContext *sdk.TraceContext `json:"trace_context,omitempty"`
}

// SDKRequest returns the SDK request view BootstrapCollector consumes. The
// grant has no SDK counterpart and is deliberately not carried over.
func (r Request) SDKRequest() sdk.Request {
	return sdk.Request{
		ProtocolVersion: r.ProtocolVersion,
		Claim:           r.Claim,
		Contract:        r.Contract,
		Config:          r.Config,
		TraceContext:    r.TraceContext,
	}
}

// ParseRequest decodes and validates one host request. It reads at most
// MaxRequestBytes, rejects unknown fields and trailing JSON, and requires
// the claim identity the result must echo back to the host. Errors never
// quote the input.
func ParseRequest(r io.Reader) (Request, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxRequestBytes+1))
	if err != nil {
		return Request{}, redactedError{msg: "read request: " + ReasonInvalidJSON, err: errors.Join(errInvalidJSON, err)}
	}
	if len(raw) > MaxRequestBytes {
		return Request{}, redactedError{msg: fmt.Sprintf("request exceeds %d bytes", MaxRequestBytes), err: errOversizeRequest}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return Request{}, decodeFailure("decode request", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Request{}, redactedError{msg: "decode request: trailing JSON value", err: errInvalidJSON}
	}
	if err := stdio.RequireProtocol(request.ProtocolVersion, sdk.ProtocolVersionV1Alpha1); err != nil {
		return Request{}, redactedError{msg: "unsupported protocol_version", err: errors.Join(errUnsupportedProtocol, err)}
	}
	if err := validateRequestClaim(request.Claim); err != nil {
		return Request{}, err
	}
	return request, nil
}

func validateRequestClaim(claim sdk.Claim) error {
	required := map[string]string{
		"claim.component_id":   claim.ComponentID,
		"claim.instance_id":    claim.InstanceID,
		"claim.collector_kind": claim.CollectorKind,
		"claim.source_system":  claim.SourceSystem,
		"claim.scope.id":       claim.Scope.ID,
		"claim.scope.kind":     claim.Scope.Kind,
		"claim.generation_id":  claim.GenerationID,
	}
	for field, value := range required {
		if strings.TrimSpace(value) == "" {
			return redactedError{msg: field + " is required", err: errInvalidClaim}
		}
	}
	if claim.CollectorKind != CollectorKind {
		return redactedError{msg: "claim.collector_kind is unsupported", err: errInvalidClaim}
	}
	return nil
}

// decodeReason renders a JSON decode failure without quoting the input.
// Unknown-field and type errors never echo untrusted field names.
func decodeReason(err error) string {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Sprintf("invalid JSON at offset %d", syntax.Offset)
	}
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		return "invalid field type"
	}
	if strings.Contains(err.Error(), "unknown field") {
		return "unknown field"
	}
	return ReasonInvalidJSON
}

// redactedError carries a message that never quotes untrusted input while
// keeping the underlying cause on the chain, so callers can still match
// *json.SyntaxError, *time.ParseError, and similar types with errors.As.
type redactedError struct {
	msg string
	err error
}

// Error returns the redacted message.
func (e redactedError) Error() string { return e.msg }

// Unwrap returns the underlying cause.
func (e redactedError) Unwrap() error { return e.err }

// decodeFailure reports a JSON decode failure by its redacted reason.
func decodeFailure(prefix string, err error) error {
	return redactedError{msg: prefix + ": " + decodeReason(err), err: errors.Join(errInvalidJSON, err)}
}
