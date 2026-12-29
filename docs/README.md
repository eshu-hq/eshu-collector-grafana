# eshu-collector-grafana documentation

Documentation for running `eshu-collector-grafana` as a stdin/stdout collector or wiring it into a Go host, configuring Grafana authentication, and understanding the emitted facts.

New here? Start with the [quickstart in the root README](../README.md#quickstart).

## Overview

- [Architecture](architecture/README.md) — how one claim flows through `cmd/collector`, `grafana`, and `grant`, plus key concepts and boundaries.

## Guides

- [Usage guide](guides/usage.md) — Grafana Service Account authentication, running `cmd/collector`, Go library wiring, and local verification.
- [Operations guide](guides/operations.md) — signal map, triage, and versioning for host-managed runs.

## Reference

- [Configuration](reference/configuration.md) — activation config fields, environment variables, authentication behavior, and Go API tables.
- [Facts](reference/facts.md) — the six emitted fact kinds, the eight read-only Grafana endpoints, and SDK module pins.
- [Telemetry](reference/telemetry.md) — `BootstrapCollector` wiring, `eshu_dp_grafana_*` metrics, spans, canonical stderr logs, and W3C propagation.

## Contributing

- [Contributing](../CONTRIBUTING.md) — local `make ci` checks, coverage floor, lint rules, and CI lane selection.
