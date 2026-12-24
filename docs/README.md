# eshu-collector-grafana documentation

Documentation for running `eshu-collector-grafana` as a stdin/stdout collector or wiring it into a Go host, configuring Grafana authentication, and understanding the emitted facts.

New here? Start with the [quickstart in the root README](../README.md#quickstart).

## Overview

- [Architecture](architecture/README.md) — how one claim flows through `cmd/collector`, `grafana`, and `grant`, plus key concepts and boundaries.

## Guides

- [Usage guide](guides/usage.md) — Grafana Service Account authentication, running `cmd/collector`, Go library wiring, and local verification.

## Reference

- [Configuration](reference/configuration.md) — activation config fields, environment variables, authentication behavior, and Go API tables.
- [Facts](reference/facts.md) — the six emitted fact kinds, the eight read-only Grafana endpoints, and SDK module pins.

## Contributing

- [Contributing](../CONTRIBUTING.md) — local `make ci` checks, coverage floor, lint rules, and CI lane selection.
