---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Architecture

## System Boundaries

**External Actors:**
- Test developers — write Go code using ultron SDK to define Attacker/Task/Plan
- Operators — start/stop plans via REST API or Web UI
- Monitoring systems — scrape Prometheus `/metrics` endpoint

**External Dependencies:**
- gRPC (master-slave communication)
- Prometheus (metrics export)
- InfluxDB v1 (optional, via handler module)

## Components

### Core Module (root package `ultron`)
Responsibilities: Attacker abstraction, Plan/Stage/Strategy lifecycle, Runner orchestration, EventBus, HTTP/gRPC servers.

Key abstractions:
- `Attacker` interface → `attacker.go`
- `Plan` / `Stage` / `ExitConditions` → `plan.go`, `stage.go`
- `AttackStrategy` / `AttackStrategyCommander` → `strategy.go`
- `Timer` → `timer.go`
- `Task` (SWRR weighted round-robin) → `task.go`
- `MasterRunner` / `SlaveRunner` / `LocalRunner` → `runner.go`
- `scheduler` → `scheduler.go`
- `slaveSupervisor` / `slaveAgent` → `supervisor.go`, `slave_agent.go`
- `slaveRunner` (slave-side logic) → `slave.go`
- `eventbus` → `eventbus.go`
- `metric` (Prometheus collector) → `metric.go`
- REST API router → `router.go`
- Config loading → `config.go`

### pkg/statistics
Responsibilities: Per-attacker stats accumulation, percentile calculation, report generation, gRPC DTO conversion.
- `AttackStatistician` / `StatisticianGroup` → `pkg/statistics/statistics.go`
- DTO conversion → `pkg/statistics/convert.go`

### pkg/genproto
Responsibilities: Generated gRPC stubs from `api/protobuf/ultron.proto` and `api/protobuf/statistics.proto`.

### attacker/fastattacker
Separate Go module. High-performance HTTP attacker using `valyala/fasthttp`.

### attacker/jsonrpc
Separate Go module. JSON-RPC 2.0 over HTTP attacker.

### attacker/mqtt
Separate Go module. MQTT v3.3 publish/subscribe attacker with client pool strategies.

### handler/influxdbv1
Separate Go module. EventBus handler that writes results/reports to InfluxDB v1.

### front/
React+TypeScript web UI. Built artifacts embedded in Go binary via `web/`.

### cmd/ultron
Entry point for standalone MasterRunner binary.

## Data Flows

### Local Plan Execution
```mermaid
sequenceDiagram
    participant User as Test Code
    participant LR as LocalRunner
    participant Master as masterRunner
    participant Slave as slaveRunner
    participant Cmd as Commander
    participant Exec as Executor(s)

    User->>LR: Launch() + StartPlan()
    LR->>Master: Launch (HTTP+gRPC)
    LR->>Slave: Connect via gRPC
    Master->>Slave: PLAN_STARTED
    Master->>Slave: NEXT_STAGE_STARTED (strategy+timer)
    Slave->>Cmd: Command(strategy, timer)
    Cmd->>Exec: spawn N goroutines
    loop every attack
        Exec->>Exec: task.PickUp().Fire(ctx)
        Exec->>Slave: stats.Record(result)
    end
    Master->>Slave: STATS_AGGREGATE (every 5s)
    Slave->>Master: Submit(stats)
    Master->>Master: EventBus.publishReport
```

### Distributed Plan Execution
```mermaid
sequenceDiagram
    participant Op as Operator (REST API)
    participant Master as MasterRunner
    participant Sched as scheduler
    participant Sup as slaveSupervisor
    participant S1 as Slave 1
    participant S2 as Slave N

    Op->>Master: POST /api/v1/plan
    Master->>Sched: start(plan)
    Sched->>Sup: StartNewPlan → batchSend PLAN_STARTED
    Sup->>S1: PLAN_STARTED
    Sup->>S2: PLAN_STARTED
    Sched->>Sup: NextStage (strategy.Split(N))
    Sup->>S1: NEXT_STAGE_STARTED (strategy/N)
    Sup->>S2: NEXT_STAGE_STARTED (strategy/N)
    loop patrol every 5s
        Sched->>Sup: Aggregate()
        Sup->>S1: STATS_AGGREGATE
        Sup->>S2: STATS_AGGREGATE
        S1->>Sup: Submit(stats)
        S2->>Sup: Submit(stats)
        Sup->>Sched: merged SummaryReport
        Sched->>Sched: check ExitConditions
    end
```

## Key Design Decisions

- **Master-Slave via gRPC server-streaming**: Master pushes events to slaves via `Subscribe` stream; slaves report back via unary `Submit`/`SendStatus` RPCs.
- **Smooth Weighted Round-Robin (SWRR)** for multi-attacker load distribution, pre-computed at init time for lock-free pickup.
- **Strategy.Split(N)** distributes concurrent users evenly across N slaves.
- **Global singleton EventBus** (initialized in `init()`) — known limitation, prevents multi-instance usage.
