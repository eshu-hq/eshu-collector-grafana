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
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	sdkseed "github.com/eshu-hq/eshu-sdk/collector/seed"

	collector "github.com/eshu-hq/eshu-collector-grafana"
	"github.com/eshu-hq/eshu-collector-grafana/internal/scopecursor"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "collector: %v\n", err)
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
		return runSeed(args[1:], stdout, getenv)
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
	flags := flag.NewFlagSet("collector", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Bool("sdk-stdio", true, "read one collector SDK host request from stdin")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	request, err := collector.ParseRequest(stdin)
	if err != nil {
		return err
	}
	handler := collector.Handler{Getenv: getenv, Now: now, Stderr: stderr}
	result, cursor := handler.HandleWithCursor(ctx, request)
	// Encode refuses a cursor on a retryable or terminal result and validates
	// every cursor wire bound before a byte reaches stdout.
	if err := scopecursor.Encode(stdout, result, cursor); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	return nil
}
