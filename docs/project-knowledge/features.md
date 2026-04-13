---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Features

## Implemented
- Single-machine load testing via LocalRunner
- Distributed load testing via MasterRunner + SlaveRunner(s)
- HTTP attacker (net/http) with prepare/check function pattern
- FastHTTP attacker (valyala/fasthttp)
- JSON-RPC 2.0 attacker
- MQTT publish/subscribe attacker with client pool strategies
- Multi-stage plan execution with exit conditions (duration, request count)
- Smooth ramp-up/ramp-down between stages (FixedConcurrentUsers strategy)
- Weighted round-robin task distribution (SWRR)
- Configurable timers: uniform random, Gaussian, nonstop
- Real-time statistics: percentiles, TPS, failure ratio, failure details
- Console table report output
- JSON report output (full history)
- Prometheus metrics export (`/metrics`, `/metrics.json`)
- InfluxDB v1 handler for result/report persistence
- Grafana dashboard template (`scripts/grafana/dashboard.json`)
- Web UI for plan creation and stats viewing
- REST API: start plan (`POST /api/v1/plan`), stop plan (`DELETE /api/v1/plan`)
- Per-request context storage (AllocateStorageInContext/StoreInContext/FromContext)
- YAML/TOML/env configuration via multiconfig
- Structured logging with zap + file rotation

## Not Implemented / Incomplete
- `slaveAgent.extras` field marked with `todo: 之后再实现`
- Custom ExitConditions beyond duration/requests (`todo 暂时不支持其他ExitConditions`)
- Authentication/authorization for REST API
- Slave reconnection/failover
