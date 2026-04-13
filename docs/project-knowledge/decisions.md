---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Decisions

## Global EventBus singleton
EventBus is initialized in `init()` as `defaultEventBus` and shared across all runners.
Simplifies wiring but prevents multi-instance usage and complicates testing.

## SWRR pre-computation for Task
Task pre-computes the full SWRR sequence at first `PickUp()` call (`sync.Once`), then uses atomic counter for lock-free access.
Trades memory for throughput in the hot path.

## Server-streaming + unary RPCs (not bidirectional streaming)
Master pushes events via `Subscribe` server stream; slaves respond via separate unary `Submit`/`SendStatus` RPCs.
Resulted in complex batch/callback aggregation mechanism in `slaveSupervisor`.

## Statistics bucketing strategy
Response times are bucketed at 1ms precision (<=100ms), 10ms (<=1s), 100ms (>1s).
Reduces memory vs. storing every raw value while maintaining reasonable percentile accuracy.

## Embedded web assets
Frontend build output is embedded into Go binary via `//go:embed web/static/*` and `//go:embed web/index.html`.
Single binary deployment with no external file dependencies.
