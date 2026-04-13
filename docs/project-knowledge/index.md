---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Project Knowledge Index — Ultron v2

- [Architecture](architecture.md) — Master-Slave distributed load testing via gRPC; 7 components in root package, 4 sub-modules
- [Tech Stack](tech-stack.md) — Go 1.22, gRPC 1.56, chi v5, Prometheus, zap; React frontend embedded via go:embed
- [Features](features.md) — HTTP/FastHTTP/JSONRPC/MQTT attackers; multi-stage plans; Prometheus+InfluxDB output; Web UI
- [Conventions](conventions.md) — Root package holds all core types; Option/Builder patterns; testify; protobuf codegen via Makefile
- [Decisions](decisions.md) — Global EventBus singleton; SWRR pre-computation; server-streaming gRPC; response time bucketing
- [Glossary](glossary.md) — 9 domain terms: Attacker, Task, Plan, Stage, Commander, Executor, Supervisor, Scheduler, SlaveAgent
