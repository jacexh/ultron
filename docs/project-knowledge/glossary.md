---
last_updated: "2026-04-13"
updated_by: "superpowers-memory:rebuild"
triggered_by_plan: null
---

# Glossary

**Attacker** — A single load-test transaction that fires requests against a target. Not an "attacker" in the security sense. → `attacker.go`

**Task** — A weighted collection of Attackers. Uses SWRR to distribute load across them. → `task.go`

**Plan** — A complete test scenario composed of ordered Stages. Has lifecycle states: Ready → Running → Finished/Interrupted. → `plan.go`

**Stage** — One phase within a Plan, defined by an AttackStrategy + Timer + ExitConditions. → `stage.go`

**Commander** — The executor pool manager that spawns/kills virtual user goroutines according to an AttackStrategy. → `strategy.go`

**Executor (fcuExecutor)** — A single goroutine representing one virtual user, running an infinite attack loop. → `strategy.go`

**Supervisor (slaveSupervisor)** — Master-side component managing all connected slave agents and orchestrating batch statistics aggregation. → `supervisor.go`

**Scheduler** — Master-side patrol loop that periodically aggregates stats, checks exit conditions, and advances stages. → `scheduler.go`

**SlaveAgent** — Master-side representation of a connected slave, holding its event channel and status. → `slave_agent.go`
