// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package grafana

import (
	"context"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

const (
	// CollectorKind is the durable collector family identifier for live
	// Grafana metadata facts.
	CollectorKind = "grafana"
	// ProviderGrafana identifies Grafana API evidence.
	ProviderGrafana = "grafana"
	// ScopeKindGrafanaInstance identifies one configured Grafana API target.
	ScopeKindGrafanaInstance = "grafana_instance"

	// SourceClassObserved marks live provider evidence.
	SourceClassObserved = "observed"
	// SourceKindGrafana marks Grafana provider evidence.
	SourceKindGrafana = "grafana"

	// RedactionVersion is the metadata-only live Grafana redaction policy.
	RedactionVersion = "observability-live-grafana-v1"
)

const (
	// FailureRetryable marks transient provider or transport failures.
	FailureRetryable = string(transport.FailureRetryable)
	// FailureRateLimited marks provider throttling as retryable.
	FailureRateLimited = string(transport.FailureRateLimited)
	// FailureAuthDenied marks authentication or authorization failures.
	FailureAuthDenied = string(transport.FailureAuthDenied)
	// FailureTerminal marks malformed or unsupported terminal failures.
	FailureTerminal = string(transport.FailureTerminal)
)

// GrafanaError carries a bounded HTTP provider failure.
type GrafanaError = transport.HTTPError

// ProviderFailure wraps a Grafana failure with a bounded failure class.
type ProviderFailure = transport.ProviderFailure

const (
	// ResourceClassFolder marks a Grafana folder resource.
	ResourceClassFolder = "folder"
	// ResourceClassDashboard marks a Grafana dashboard resource.
	ResourceClassDashboard = "dashboard"
	// ResourceClassDatasource marks a Grafana datasource resource.
	ResourceClassDatasource = "datasource"
	// ResourceClassAlertRule marks a Grafana alert rule resource.
	ResourceClassAlertRule = "alert_rule"
	// ResourceClassContactPoint marks a Grafana notification contact point.
	ResourceClassContactPoint = "contact_point"
	// ResourceClassActiveAlert marks a live Grafana active alert.
	ResourceClassActiveAlert = "active_alert"
)

const (
	// FreshnessCurrent marks a live response observed during the current scan.
	FreshnessCurrent = "current"
	// FreshnessUnknown marks a source-local freshness gap.
	FreshnessUnknown = "unknown"
	// FreshnessStale marks live evidence older than the configured freshness window.
	FreshnessStale = "stale"
	// FreshnessPermissionHidden marks provider data hidden by credentials.
	FreshnessPermissionHidden = "permission_hidden"
)

const (
	// OutcomeObserved marks live provider evidence that was accepted.
	OutcomeObserved = "observed"
	// OutcomePartial marks an incomplete source-local read.
	OutcomePartial = "partial"
	// OutcomePermissionHidden marks evidence hidden by provider permissions.
	OutcomePermissionHidden = "permission_hidden"
	// OutcomeUnsupported marks a provider endpoint outside the supported API.
	OutcomeUnsupported = "unsupported"
	// OutcomeRejected marks malformed or unsafe source data.
	OutcomeRejected = "rejected"
	// OutcomeStale marks accepted evidence outside the configured freshness window.
	OutcomeStale = "stale"
)

const (
	// MatchStateNotCompared means reducer comparison has not run.
	MatchStateNotCompared = "not_compared"
	// MatchStateMatchedDeclared means a live UID has a declared counterpart.
	MatchStateMatchedDeclared = "matched_declared"
)

const (
	// DriftReasonManualProviderResource marks resources likely created in the UI.
	DriftReasonManualProviderResource = "manual_provider_resource"
	// WarningManualProviderResource marks manual provider-only resources.
	WarningManualProviderResource = "manual_provider_resource"
	// WarningPermissionHidden marks permission-hidden provider data.
	WarningPermissionHidden = "permission_hidden"
	// WarningRateLimited marks provider rate limiting.
	WarningRateLimited = "rate_limited"
	// WarningUnsupported marks an unsupported provider endpoint.
	WarningUnsupported = "unsupported"
	// WarningPartial marks a partial read.
	WarningPartial = "partial"
	// WarningStale marks provider evidence older than the freshness window.
	WarningStale = "stale"
	// WarningTruncated marks a resource class where the client-side
	// resource_limit cap dropped records the provider actually returned.
	WarningTruncated = "truncated"
)

// EnvelopeContext carries durable fact-envelope identity for Grafana facts.
// FencingToken is host-set from claim.fencing_token at cutover (the host
// enforces fencing; this repo only carries the value); see README
// "Deferred to the host".
type EnvelopeContext struct {
	ScopeID             string
	GenerationID        string
	CollectorInstanceID string
	FencingToken        int64
	ObservedAt          time.Time
	SourceURI           string
	SourceInstanceID    string
}

// Resource is one bounded live Grafana folder, dashboard, or datasource.
type Resource struct {
	Class              string
	ID                 int64
	UID                string
	Title              string
	Name               string
	FolderUID          string
	FolderTitle        string
	DatasourceType     string
	Access             string
	IsDefault          *bool
	URL                string
	SanitizedURL       string
	URLFingerprint     string
	URLRedacted        bool
	Tags               []string
	DatasourceUIDs     []string
	DatasourceNames    []string
	DatasourceTypes    []string
	PanelCount         *int
	ReferencedMetrics  []string
	ReferencedQueries  []string
	ReferencedLabels   []observabilityv1.LabelValueSet
	UpdatedAt          time.Time
	ManuallyCreated    bool
	DriftReason        string
	DeclaredMatchState string
	FreshnessState     string
	Outcome            string
}

// AlertRule is one bounded live Grafana alert-rule observation.
type AlertRule struct {
	UID                     string
	Title                   string
	RuleGroup               string
	FolderUID               string
	FolderTitle             string
	DatasourceUID           string
	DatasourceUIDs          []string
	Condition               string
	Expression              string
	State                   string
	Model                   map[string]any
	Labels                  map[string]string
	Annotations             map[string]string
	ReferencedMetrics       []string
	ReferencedLabels        []observabilityv1.LabelValueSet
	SanitizedURL            string
	ActiveAlertCount        *int
	UpdatedAt               time.Time
	For                     string
	NoDataState             string
	ExecErrState            string
	ContactPoint            string
	NotificationURL         string
	QueryModelRedacted      bool
	ContactPointRedacted    bool
	NotificationURLRedacted bool
	DeclaredMatchState      string
	FreshnessState          string
	Outcome                 string
}

// ContactPoint is one bounded live Grafana notification contact point and its
// associated routing policy matchers. Secret fields (webhook URLs, routing
// keys, integration keys, tokens, passwords, private emails) are never stored.
type ContactPoint struct {
	UID                   string
	Name                  string
	IntegrationType       string
	TargetIdentifier      string
	RouteMatchers         map[string]string
	Routes                []observabilityv1.NotificationRoute
	IsDefault             *bool
	DisableResolveMessage *bool
	UpdatedAt             time.Time
	Redacted              bool
}

// ActiveAlert is one bounded live Grafana firing, pending, or suppressed alert.
type ActiveAlert struct {
	UID                   string
	Fingerprint           string
	RuleUID               string
	RuleName              string
	GroupName             string
	State                 string
	Severity              string
	Labels                map[string]string
	Annotations           map[string]string
	ActiveAt              time.Time
	UpdatedAt             time.Time
	SanitizedGeneratorURL string
	Value                 string
}

// Warning is one bounded coverage or redaction warning.
type Warning struct {
	ResourceClass string
	ResourceID    string
	Reason        string
}

// CollectionStats carries bounded counters for telemetry and tests.
type CollectionStats struct {
	PagesFetched  int
	Resources     int
	Rules         int
	ContactPoints int
	ActiveAlerts  int
	Warnings      int
	Redactions    int
	RateLimits    int
	Retries       int
	Partial       bool
	// Truncated is true when any resource class hit its client-side
	// resource_limit or search page cap and dropped provider-returned records.
	Truncated bool
}

// CollectionResult is one bounded Grafana metadata snapshot.
type CollectionResult struct {
	Resources     []Resource
	Rules         []AlertRule
	ContactPoints []ContactPoint
	ActiveAlerts  []ActiveAlert
	Warnings      []Warning
	ObservedAt    time.Time
	Stats         CollectionStats
}

// EvidenceClient fetches bounded Grafana metadata for one target.
type EvidenceClient interface {
	CollectObservedMetadata(context.Context, TargetConfig) (CollectionResult, error)
}

// ClientFactory builds a Grafana evidence client for a validated target.
type ClientFactory func(TargetConfig) (EvidenceClient, error)

// SourceConfig configures one claim-driven Grafana source.
type SourceConfig struct {
	CollectorInstanceID string
	Targets             []TargetConfig
	ClientFactory       ClientFactory
	Now                 func() time.Time
	Metrics             MetricsRecorder
}

// TargetConfig describes one Grafana API target.
type TargetConfig struct {
	Provider             string
	ScopeID              string
	InstanceID           string
	BaseURL              string
	Token                string
	ResourceLimit        int
	MaxSearchPages       int
	DashboardConcurrency int
	StaleAfter           time.Duration
	Enabled              bool
	DeclaredUIDs         map[string]struct{}
	ObservedOnlyHint     bool
}

// HTTPClientConfig configures the bounded Grafana REST client.
type HTTPClientConfig struct {
	BaseURL string
	Token   string
	Client  HTTPDoer
	Now     func() time.Time
}

// HTTPDoer is the subset of *http.Client used by HTTPClient.
type HTTPDoer = transport.HTTPDoer
