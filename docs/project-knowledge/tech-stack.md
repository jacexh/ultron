---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Tech Stack

## Language
- Go 1.22 (go.mod), workspace via go.work (go 1.18 compat)

## Core Dependencies
- `google.golang.org/grpc` v1.56.3 — master-slave RPC
- `google.golang.org/protobuf` v1.30.0 — protobuf serialization
- `github.com/golang/protobuf` v1.5.3 — legacy protobuf (mixed usage)
- `github.com/go-chi/chi/v5` v5.0.4 — HTTP router
- `github.com/prometheus/client_golang` v1.11.1 — Prometheus metrics
- `github.com/prometheus/prom2json` v1.3.0 — metrics JSON conversion
- `github.com/olekukonko/tablewriter` v0.0.5 — console report tables
- `go.uber.org/zap` v1.19.1 — structured logging
- `github.com/stretchr/testify` v1.7.1 — test assertions
- `github.com/google/uuid` v1.3.0 — slave ID generation
- `golang.org/x/sync` — errgroup for concurrent operations

## Attacker Module Dependencies
- `github.com/valyala/fasthttp` — fastattacker module
- `github.com/eclipse/paho.mqtt.golang` — MQTT attacker module

## Handler Module Dependencies
- `github.com/influxdata/influxdb1-client` — InfluxDB v1 handler

## Frontend
- React + TypeScript (in `front/`)
- Built assets embedded via Go `embed` (in `web/`)

## Build & Tooling
- Makefile: `proto` (protoc codegen), `test` (race+coverage), `benchmark`, `ultron` (run master)
- protoc-gen-go v1.26, protoc-gen-go-grpc v1.1
- CI: GitHub Actions (`ci.yml`, `codeql-analysis.yml`)
- Coverage: Codecov
