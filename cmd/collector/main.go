// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Command collector is the Eshu Grafana collector entrypoint. With no
// arguments (or --sdk-stdio) it serves one claim: it reads one
// collector-sdk/v1alpha1 request from stdin and writes one result to
// stdout.
//
// The request carries the claim and the activation config. The host
// delivers no grant, so host-side admission is the operative gate and only
// a delivered-but-unusable grant ends terminal with zero facts.
//
// Telemetry runs through eshu-sdk/otel BootstrapCollector: it joins the
// host W3C traceparent (request trace_context, then TRACEPARENT/TRACESTATE
// env), records the eshu_dp_grafana_* metrics for sdk.Result.Telemetry,
// exports bounded OTLP spans, and logs canonical JSON to stderr only, so
// stdout remains pure JSON collector.Result. See
// docs/reference/telemetry.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/scopecursor"
	sdkseed "github.com/eshu-hq/eshu-sdk/collector/seed"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	collector "github.com/eshu-hq/eshu-collector-grafana"
	"github.com/eshu-hq/eshu-collector-grafana/grant"
)

// telemetryDeps carries test-only telemetry hooks for runClaimWithDeps. The
// zero value is the production path.
type telemetryDeps struct {
	disableGlobalProviders bool
	spanProcessor          sdktrace.SpanProcessor
	maxResultBytes         int64
	afterHandle            func()
}

func main() {
	// run logs one bounded canonical JSON error to stderr itself; main
	// never echoes a raw error string that could carry untrusted input.
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv); err != nil {
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
) error {
	if len(args) > 0 && args[0] == "seed" {
		if err := runSeed(args[1:], stdout, getenv); err != nil {
			logBootstrapError(ctx, stderr, getenv, "collector.seed_failed", "seed failed", collector.ReasonSeedFailed)
			return err
		}
		return nil
	}
	return runClaim(ctx, args, stdin, stdout, stderr, getenv, time.Now)
}

// runSeed implements the `seed` subcommand used by the component-extension
// host init container: it stages this binary and the embedded component
// manifest into the --dest directory through the shared SDK seed command,
// stamping --image-ref (or COLLECTOR_IMAGE_REF) into the manifest.
func runSeed(args []string, stdout io.Writer, getenv func(string) string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("seed: locate binary: %w", err)
	}
	return sdkseed.Run(args, stdout, getenv, self, collector.ManifestYAML)
}

func runClaim(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	now func() time.Time,
) error {
	return runClaimWithDeps(ctx, args, stdin, stdout, stderr, getenv, now, telemetryDeps{})
}

func runClaimWithDeps(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	now func() time.Time,
	tdeps telemetryDeps,
) error {
	flags := flag.NewFlagSet("collector", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Bool("sdk-stdio", true, "read one collector SDK host request from stdin")
	if err := flags.Parse(args); err != nil {
		logBootstrapError(ctx, stderr, getenv, "collector.decode_request_failed", "decode SDK request failed", collector.ReasonInvalidClaim)
		return err
	}
	if flags.NArg() > 0 {
		err := errors.New("unexpected argument")
		logBootstrapError(ctx, stderr, getenv, "collector.decode_request_failed", "decode SDK request failed", collector.ReasonInvalidClaim)
		return err
	}
	request, err := collector.ParseRequest(stdin)
	if err != nil {
		logBootstrapError(ctx, stderr, getenv, "collector.decode_request_failed", "decode SDK request failed", collector.RequestErrorReason(err))
		return err
	}
	signalCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	rtCtx, rt := bootstrapTelemetry(signalCtx, stderr, request, getenv, tdeps)

	handler := collector.Handler{Getenv: getenv, Now: now}
	if rt != nil {
		handler.Meter = rt.Meter("")
		handler.Tracer = rt.Tracer("")
		handler.Logger = rt.Logger
		defer func() { _ = rt.Shutdown(context.WithoutCancel(rtCtx)) }()
	} else {
		// Preserve canonical stderr logging (including scope_cursor
		// diagnostics) when non-fatal OTEL bootstrap fails.
		handler.Logger = fallbackLogger(stderr)
	}
	result, cursor := handler.HandleWithCursor(rtCtx, request)
	if tdeps.afterHandle != nil {
		tdeps.afterHandle()
	}
	if rt != nil {
		if tel, telErr := rt.CollectTelemetry(context.WithoutCancel(rtCtx)); telErr != nil {
			rt.Logger.WarnContext(context.WithoutCancel(rtCtx), "collect telemetry delta failed",
				telemetrycontract.EventAttr("collector.telemetry_collect_failed"),
				slog.String("reason", collector.ReasonTelemetryCollectFail),
			)
		} else if tel != nil {
			if tel.Validate() != nil {
				rt.Logger.WarnContext(context.WithoutCancel(rtCtx), "telemetry delta invalid",
					telemetrycontract.EventAttr("collector.telemetry_invalid"),
					slog.String("reason", collector.ReasonTelemetryInvalid),
				)
			} else {
				result.Telemetry = tel
			}
		}
	}
	// Marshal after attaching Telemetry so the cap accounts for it. Over
	// cap, drop Telemetry (never facts) and re-marshal before stdout.
	maxResultBytes := tdeps.maxResultBytes
	if maxResultBytes <= 0 {
		maxResultBytes = collector.MaxResultBytes
	}
	payload, err := scopecursor.MarshalResult(result, cursor)
	if err != nil {
		logWriteFailure(ctx, stderr, getenv, rt, rtCtx)
		return fmt.Errorf("write result: %w", err)
	}
	if result.Telemetry != nil && int64(len(payload)+1) > maxResultBytes {
		result.Telemetry = nil
		if rt != nil {
			rt.Logger.WarnContext(context.WithoutCancel(rtCtx), "telemetry dropped over result cap",
				telemetrycontract.EventAttr("collector.telemetry_dropped_over_cap"),
				slog.Int64("max_result_bytes", maxResultBytes),
			)
		}
		payload, err = scopecursor.MarshalResult(result, cursor)
		if err != nil {
			logWriteFailure(ctx, stderr, getenv, rt, rtCtx)
			return fmt.Errorf("write result: %w", err)
		}
	}
	if rt != nil {
		logSummary(context.WithoutCancel(rtCtx), rt.Logger, result)
		// Flush bounded OTLP spans before writing the result; shutdown is
		// non-fatal and capped by the SDK default timeout.
		_ = rt.Shutdown(context.WithoutCancel(rtCtx))
	}
	payload = append(payload, '\n')
	if n, wErr := stdout.Write(payload); wErr != nil || n != len(payload) {
		logBootstrapError(ctx, stderr, getenv, "collector.write_result_failed", "write result failed", collector.ReasonWriteResultFailed)
		if wErr != nil {
			return fmt.Errorf("write result: %w", wErr)
		}
		return fmt.Errorf("write result: %w", io.ErrShortWrite)
	}
	return nil
}

func logWriteFailure(ctx context.Context, stderr io.Writer, getenv func(string) string, rt *sdkotel.CollectorRuntime, rtCtx context.Context) {
	if rt != nil {
		_ = rt.Shutdown(context.WithoutCancel(rtCtx))
	}
	logBootstrapError(ctx, stderr, getenv, "collector.write_result_failed", "write result failed", collector.ReasonWriteResultFailed)
}

// bootstrapTelemetry runs BootstrapCollector for one claim. Telemetry is
// strictly non-fatal: a bootstrap failure degrades to no Result.Telemetry
// rather than failing the claim. TRACEPARENT/TRACESTATE are read through
// the injectable getenv when the request carries no trace_context, so hosts
// on legacy protocols still propagate via the process environment (the SDK
// itself also falls back to the process env when TraceContext is nil).
func bootstrapTelemetry(
	ctx context.Context,
	stderr io.Writer,
	request collector.Request,
	getenv func(string) string,
	tdeps telemetryDeps,
) (context.Context, *sdkotel.CollectorRuntime) {
	sdkReq := request.SDKRequest()
	if sdkReq.TraceContext == nil && getenv != nil {
		if tp := strings.TrimSpace(getenv("TRACEPARENT")); tp != "" {
			sdkReq.TraceContext = &sdk.TraceContext{
				Traceparent: tp,
				Tracestate:  strings.TrimSpace(getenv("TRACESTATE")),
			}
		}
	}
	rtCtx, rt, err := sdkotel.BootstrapCollector(ctx, sdkotel.CollectorConfig{
		ServiceName:            collector.ServiceName,
		ServiceVersion:         grant.Version,
		Component:              "collector",
		RuntimeRole:            "collector",
		LogWriter:              stderr,
		DisableGlobalProviders: tdeps.disableGlobalProviders,
	}, sdkReq)
	if err != nil {
		logBootstrapError(ctx, stderr, getenv, "collector.telemetry_bootstrap_failed", "bootstrap collector telemetry failed", collector.ReasonInvalidOTLPConfig)
		return ctx, nil
	}
	if tdeps.spanProcessor != nil {
		rt.TracerProvider.RegisterSpanProcessor(tdeps.spanProcessor)
	}
	return rtCtx, rt
}

// logSummary emits one canonical structured JSON log record to stderr via
// the bootstrapped telemetrycontract logger. It carries counts and bounded
// identifiers only: never a token, URL, or provider body.
func logSummary(ctx context.Context, logger *slog.Logger, result sdk.Result) {
	failureClass := ""
	warningCount := 0
	for _, status := range result.Statuses {
		if status.FailureClass != "" {
			failureClass = status.FailureClass
		}
		warningCount += status.WarningCount
	}
	attrs := []any{
		telemetrycontract.EventAttr("collector.claim_completed"),
		slog.String("state", collector.BoundedResultState(result.State)),
		slog.Int("fact_count", len(result.Facts)),
		slog.Int("warning_count", warningCount),
	}
	attrs = append(attrs, telemetrycontract.FailureClassAttr(collector.BoundedFailureClass(failureClass)))
	logger.InfoContext(ctx, "collector claim completed", attrs...)
}

func fallbackLogger(stderr io.Writer) *slog.Logger {
	b, bErr := telemetrycontract.NewBootstrap(collector.ServiceName)
	if bErr != nil {
		return nil
	}
	return telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", stderr)
}

// logBootstrapError logs one canonical JSON error with a closed bounded
// reason code only; raw errors, URLs, and untrusted input never reach it.
// Trace context is read through the injectable getenv, not the process env.
func logBootstrapError(ctx context.Context, stderr io.Writer, getenv func(string) string, event, msg, reason string) {
	logger := fallbackLogger(stderr)
	if logger == nil {
		return
	}
	tracedCtx := extractTraceFromGetenv(ctx, getenv)
	logger.ErrorContext(tracedCtx, msg,
		telemetrycontract.EventAttr(event),
		slog.String("reason", reason),
	)
}

func extractTraceFromGetenv(ctx context.Context, getenv func(string) string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if getenv == nil {
		return sdkotel.ExtractTraceContextFromEnv(ctx)
	}
	tp := strings.TrimSpace(getenv("TRACEPARENT"))
	if tp == "" {
		return ctx
	}
	carrier := propagation.MapCarrier{"traceparent": tp}
	if ts := strings.TrimSpace(getenv("TRACESTATE")); ts != "" {
		carrier["tracestate"] = ts
	}
	return propagation.TraceContext{}.Extract(ctx, carrier)
}
