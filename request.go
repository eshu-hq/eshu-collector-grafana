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
		return Request{}, fmt.Errorf("read request: %w", err)
	}
	if len(raw) > MaxRequestBytes {
		return Request{}, fmt.Errorf("request exceeds %d bytes", MaxRequestBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return Request{}, decodeFailure("decode request", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Request{}, errors.New("decode request: trailing JSON value")
	}
	if err := stdio.RequireProtocol(request.ProtocolVersion, sdk.ProtocolVersionV1Alpha1); err != nil {
		return Request{}, err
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
			return fmt.Errorf("%s is required", field)
		}
	}
	if claim.CollectorKind != CollectorKind {
		return fmt.Errorf("claim.collector_kind %q is not %q", claim.CollectorKind, CollectorKind)
	}
	return nil
}

// decodeReason renders a JSON decode failure without quoting the input.
func decodeReason(err error) string {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Sprintf("invalid JSON at offset %d", syntax.Offset)
	}
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		return fmt.Sprintf("invalid type for field %q", typ.Field)
	}
	return strings.TrimSpace(err.Error())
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
	return redactedError{msg: prefix + ": " + decodeReason(err), err: err}
}
