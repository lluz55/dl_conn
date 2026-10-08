---
type: task
title: "O21 — Prometheus observability endpoint"
description: "Add an opt-in, loopback-only Prometheus endpoint for operator metrics without exposing authenticated host telemetry or sensitive signaling data."
timestamp: 2026-10-08T00:00:00Z
---

# O21 — Prometheus observability endpoint

## Origin

The n100 NixOS configuration prepared Prometheus and node_exporter as
localhost-only services. `dl_conn` needed the matching daemon-side contract:
operator metrics that Prometheus can scrape locally, without reusing the
session-protected `/api/host/telemetry` route or exposing tunnel/signaling
secrets.

## Items

- [x] **Configuration contract.** Added `prometheus.enabled`,
  `prometheus.listenAddress`, and `prometheus.port`; default is disabled,
  `127.0.0.1`, and `9102`, with validation rejecting non-loopback addresses.
- [x] **CLI and NixOS integration.** Added CLI overrides and
  `services.dl-conn.prometheus` options that pass loopback scrape settings to
  the daemon without opening firewall ports.
- [x] **Metrics endpoint.** Added a separate Prometheus listener that starts
  only when enabled, serves `/metrics`, uses the official Prometheus Go client,
  and registers runtime/process/build collectors.
- [x] **Daemon metrics.** Exported low-cardinality operational state: tunnel
  readiness/running/stale/start count, Nostr discovery counters by fixed result,
  authorized npub count, and visible service-health counts by fixed status.
- [x] **Sensitive-data boundary.** Metrics intentionally exclude nsecs, npubs,
  tokens, tunnel URLs, client addresses, arbitrary paths, user telemetry
  snapshots, and per-service labels.
- [x] **Documentation and tests.** Updated config example, README, runbook, OKF
  log, and tests for default-off behavior, loopback binding, Prometheus format,
  low-cardinality labels, and absence of sensitive values.

## Definition of Done

1. With `prometheus.enabled=false`, no Prometheus listener is opened.
2. With Prometheus enabled on `127.0.0.1`, `/metrics` returns Prometheus text
   format containing `dl_conn_*` operational metrics and standard collectors.
3. Non-loopback listen addresses are rejected by config validation and by the
   NixOS module assertion.
4. Metrics contain no tunnel URL, npub, token, arbitrary path, client IP, user
   telemetry sample, or service-specific label.
5. Required checks pass: `go test ./...`, `golangci-lint run`, `go vet ./...`,
   `node web/tests/*.js`, `scripts/check-okf.sh`, and `nix build`.

## Cross-links

- Concepts: [architecture.md](../concepts/architecture.md),
  [host-telemetry.md](../concepts/host-telemetry.md),
  [security.md](../concepts/security.md).
- Operational docs: [../../runbook.md](../../runbook.md),
  [../../../config.example.yaml](../../../config.example.yaml).
