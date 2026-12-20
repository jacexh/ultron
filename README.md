# Ultron

[![Go Report Card](https://goreportcard.com/badge/github.com/jacexh/ultron)](https://goreportcard.com/report/github.com/jacexh/ultron)
[![codecov](https://codecov.io/gh/jacexh/ultron/branch/master/graph/badge.svg)](https://codecov.io/gh/jacexh/ultron)
[![GoDoc](https://pkg.go.dev/badge/github.com/jacexh/ultron/v3.svg)](https://pkg.go.dev/github.com/jacexh/ultron/v3)
[![Ultron CI](https://github.com/jacexh/ultron/actions/workflows/ci.yml/badge.svg)](https://github.com/jacexh/ultron/actions/workflows/ci.yml)
[![CodeQL](https://github.com/jacexh/ultron/actions/workflows/codeql-analysis.yml/badge.svg)](https://github.com/jacexh/ultron/actions/workflows/codeql-analysis.yml)

A distributed load testing library for Go: load test scripts are Go code. A
Controller and any number of Workers make a cluster, or a single process runs
the test Local.

- Closed Model (a number of Virtual Users) and Open Model (an Arrival Rate),
  Stage by Stage, with linear Ramps.
- Figures split by Stage and by its Ramp and Steady segments; Service Time
  and Response Time; Dropped Attacks and Start Lag reported as they are.
- User journeys measured Step by Step inside one Attack.
- Thresholds judged on every Stage, and an exit code for CI.
- Workers that leave or join while a Run is in progress: the load is
  rebalanced.

![A Run in the Web UI](docs/images/web-run.png)

Upgrading from v2? See [Migrating from v2](docs/migrating-from-v2.md). The
design is in [the v3 spec](docs/spec/v3.md) (Chinese), and the vocabulary in
[GLOSSARY.md](GLOSSARY.md).

## Install

Go 1.25 or later.

```bash
go get github.com/jacexh/ultron/v3
```

## A first load test

An **Attacker** is one kind of action; every execution of it is an
**Attack**. A **Mix** weighs Attackers against each other. A **Plan** is a
sequence of **Stages**, each with a Load Model and an Exit Condition.
`ultron.Run` executes the Plan once and returns the Report.

```go
package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/jacexh/ultron/v3"
)

func main() {
	get := func(name, url string) ultron.Attacker {
		return ultron.NewHTTPAttacker(name,
			ultron.WithPrepareFunc(func(ctx context.Context) (*http.Request, error) {
				return http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			}),
			ultron.WithCheckFuncs(ultron.CheckHTTPStatusCode),
		)
	}
	mix := ultron.NewMix()
	mix.Add(get("home", "http://localhost:8080/"), 2) // twice as often as search
	mix.Add(get("search", "http://localhost:8080/search?q=ultron"), 1)

	plan := ultron.NewPlan("shop")
	plan.AddStages(
		// 200 Virtual Users, reached over 30s, for 5 minutes.
		ultron.Stage{
			Load: ultron.ClosedModel{Concurrency: 200, Ramp: 30 * time.Second},
			Exit: ultron.ExitAfter(5 * time.Minute),
		},
		// Then 5000 Attacks per second, reached over a minute, for 5 minutes.
		ultron.Stage{
			Load: ultron.OpenModel{ArrivalRate: 5000, Ramp: time.Minute},
			Exit: ultron.ExitAfter(5 * time.Minute),
		},
	)
	plan.Threshold(
		ultron.For("search").P99().AtMost(200*time.Millisecond),
		ultron.ForAll().FailureRatio().AtMost(0.01),
	)

	// Ctrl-C aborts the Run.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	report, err := ultron.Run(ctx, plan,
		ultron.WithMix(mix),
		ultron.WithOutput(ultron.NewConsoleOutput(os.Stdout)),
		ultron.WithOutput(ultron.NewJSONFileOutput("report.json")),
	)
	os.Exit(ultron.ExitCode(report, err)) // 0 passed, 1 a Threshold failed, 2 anything else
}
```

The library never exits the process and reads no flags, environment
variables or configuration files: everything is passed as Go options, and
your `main` decides.

### Load Models and Exit Conditions

| | `ClosedModel` | `OpenModel` |
|---|---|---|
| Target level | `Concurrency`: Virtual Users | `ArrivalRate`: Attacks started per second, fractional allowed |
| `Ramp` | linear, from the level the previous Stage ended at | the same |
| Think Time | `ThinkTime` between two Attacks of a Virtual User | none |
| Virtual Users | `Concurrency` | created on demand, up to `MaxVirtualUsers` (default 10 × `ArrivalRate`) |

Under the Open Model an Attack that cannot start on time is **Dropped**, not
queued: no Virtual User free, or the load generator itself too late. The
Report counts both, and Response Time is measured from the planned moment.

A Stage ends with `ultron.ExitAfter(d)` (Ramp included),
`ultron.ExitAfterAttacks(n)` (not strict: it may overshoot by about one
report period of Attacks), or both with `.Or`, whichever comes first. A Stage
without an Exit Condition runs until stopped; only the last Stage may do so,
and `ultron.Run` rejects such a Plan.

`plan.SetAttackTimeout(d)` gives every Attack a deadline through its `ctx`.

### Thresholds and the exit code

Thresholds are Go values on the Plan (every Stage) or on one Stage
(`Stage.Thresholds`). They are judged on the Steady segment of each Stage:

```go
ultron.For("login").P99().AtMost(200 * time.Millisecond) // Response Time quantile
ultron.ForAll().FailureRatio().AtMost(0.01)
ultron.ForAll().Throughput().AtLeast(1000)
ultron.ForAll().DroppedRatio().AtMost(0.001)              // Open Model
ultron.NoWarnings()
ultron.Custom("at least 1000 checkouts", func(seg *ultron.SegmentReport) bool { return seg.Total.Attacks >= 1000 })
ultron.ForAll().FailureRatio().AtMost(0.05).AbortOnFail() // abort the Run as soon as it fails
```

Quantile Thresholds look at Response Time under the Open Model and Service
Time under the Closed Model, of the successful Attacks. `ultron.ExitCode`
turns the outcome into 0 (passed), 1 (a Threshold failed) or 2 (aborted, too
few Workers, timeout or other error).

## Distributed: Controller and Workers

The Controller runs the Plan and the Outputs; Workers run the Attacks. Both
build the Mix from the same code, and every Worker of a Run must have the
same Attacker names and weights. The load of every Stage is split evenly
among the Workers online, and rebalanced when one leaves or joins.

Controller, one-shot: wait for the Workers, run the Plan once, exit.

```go
lis, err := net.Listen("tcp", ":2021")
if err != nil {
	log.Fatal(err)
}
report, err := ultron.Run(ctx, plan,
	ultron.WithListener(lis),
	ultron.WithMix(mix),               // optional: the reference Mix
	ultron.WithExpectedWorkers(4),     // start once 4 Workers are online (wait at most 60s)
	ultron.WithMinWorkers(2),          // abort if fewer than 2 remain
	ultron.WithOutput(ultron.NewConsoleOutput(os.Stdout)),
)
os.Exit(ultron.ExitCode(report, err))
```

Worker:

```go
err := ultron.RunWorker(ctx, mix,
	ultron.WithControllerAddress("controller:2021"),
	ultron.WithOneShot(), // return once the Run is over; by default a Worker stays and reconnects
)
```

Everything else (report interval, limits, timeouts) is set on the
Controller and handed to the Workers. Without transport credentials
(`ultron.WithServerOptions`, `ultron.WithDialOptions`) the gRPC connection is
not encrypted. The programs in [`example/`](example) run the same load test
Local, as a Controller and as Workers.

**Resident Controller, REST and Web UI.** A Controller can also stay up and
take Plans from a REST API or its Web UI, one Run at a time, judging
Thresholds the same way; Thresholds submitted that way use the built-in
conditions only, and the Mix is always the one compiled into the Workers.

```go
ctl, err := ultron.NewController(plan, // the default Plan of the submission form; nil for none
	ultron.WithMix(mix),               // Local; or ultron.WithListener(lis) for Workers
)
if err != nil {
	log.Fatal(err)
}
srv := &http.Server{Addr: ":2017", Handler: ctl}
go srv.ListenAndServe()
err = ctl.Serve(ctx) // until ctx ends; then the Run in progress is aborted
```

`*ultron.Controller` is an `http.Handler`: the REST API under `/api/v1/`
(described by [`api/openapi.json`](api/openapi.json), also served at
`/api/v1/openapi.json`), the Web UI at `/` and the Prometheus metrics at
`/metrics`. The library does not listen for HTTP itself; mount it on your
own server. The interface has no authentication. A submitted Run waits for
the Workers it is told to expect (`WithExpectedWorkers`, or `expectedWorkers`
in the submission); otherwise it starts with the Workers online, or is
refused when they are fewer than `WithMinWorkers`.
[`example/resident`](example/resident) is a complete program.

The Web UI has two pages. **Run** is the Plan form while no Run is in
progress, then the Run itself: the verdict so far, the load curve, the
trends of the selected Stage against its Thresholds, and the figures per
Attacker and Step; once the Run is over, the Report can be downloaded from
it. **Workers** lists the Workers online and those that left the Run.

| Planning a Run | Workers |
|---|---|
| ![The Plan form](docs/images/web-plan.png) | ![The Workers page](docs/images/web-workers.png) |

Its source is in [`web/`](web); the build is committed and embedded, so
building ultron needs no Node.

## Writing Attackers

An Attacker is any type with `Name() string` and
`Fire(ctx context.Context) error`. A non-nil error makes the Attack a
Failure, counted by category (the error text, or the result of a
`FailureCategory() string` method on the error). Panics are caught and
counted as the category `panic`. Return `ultron.ErrSkip` to leave an Attack
out of the figures.

Inside `Fire`:

```go
func (a *checkout) Fire(ctx context.Context) error {
	// One state per Virtual User, created on first use, kept for the Run.
	// A Close() error method is called when the Virtual User goes away.
	sess, err := ultron.State(ctx, func(ctx context.Context) (*session, error) {
		return login(ctx) // not counted in this Attack; wrap it in a Step to measure it
	})
	if err != nil {
		return err
	}
	// A Step has its own row under the Attacker: "checkout / browse".
	if err := ultron.Step(ctx, "browse", func(ctx context.Context) error {
		return sess.browse(ctx)
	}); err != nil {
		return err
	}
	// A wait that is part of the journey but not of what is measured.
	if err := ultron.Sleep(ctx, 2*time.Second); err != nil {
		return err
	}
	ultron.Count(ctx, "items", 3)                 // custom counter
	ultron.Observe(ctx, "cart_value", sess.total) // custom distribution
	return ultron.Step(ctx, "pay", sess.pay)
}
```

**`time.Sleep` counts.** Only `ultron.Sleep` is left out of the Service Time
of the Attack and of its Steps. Time spent in `time.Sleep`, or in any other
wait inside `Fire`, counts as if the system under test took it. When the Run
is aborted, `ultron.Sleep` returns at once; `time.Sleep` does not.

Every Attacker has at most 100 Step names, 50 Failure categories and 20
custom metrics by default (`WithStepLimit`, `WithFailureCategoryLimit`,
`WithMetricLimit`); names beyond them are grouped as `(other)` or dropped,
with a warning.

### Test data

ultron has no data source of its own. Two indexes, both from `ctx`, let you
split your data:

- `ultron.WorkerIndex(ctx)`: the index the Controller gave the Worker when
  it registered, from 0. Indexes are never reused while the Controller runs:
  **a Worker that reconnects is a new Worker with a new, larger index.**
  Splitting data into blocks by Worker index must leave room for that: plan
  more blocks than Workers, or wrap the index around.
- `ultron.VirtualUserIndex(ctx)`: the index of the Virtual User within its
  Worker, from 0.

Common ways to split:

```go
// Shared data, any row will do: each Worker takes the rows in turn.
var next atomic.Uint64
row := rows[next.Add(1)%uint64(len(rows))]

// One row per Virtual User, never shared (accounts that must not log in
// twice): a block of rows per Worker, wrapped around for the Workers that
// reconnect. perWorker is the most Virtual Users one Worker runs.
w, _ := ultron.WorkerIndex(ctx)
vu, _ := ultron.VirtualUserIndex(ctx)
account := accounts[(w*perWorker+vu)%len(accounts)]

// Pick the account once, in the Virtual User's state, so that it stays the
// same for the whole Run.
sess, err := ultron.State(ctx, func(ctx context.Context) (*session, error) {
	return login(ctx, account)
})

// Values used only once (sign-ups, order numbers): build them from both
// indexes and a counter kept in the Virtual User's state; add a prefix per
// Run to keep them unique across Runs.
id := fmt.Sprintf("%s-w%d-vu%d-%d", runID, w, vu, sess.seq)
sess.seq++
```

### The built-in HTTP Attacker

`ultron.NewHTTPAttacker` sends one `net/http` request per Attack:
`WithPrepareFunc` builds it, `WithCheckFuncs` checks the response
(`CheckHTTPStatusCode` fails on 4xx and 5xx). `WithClient`, `WithTimeout`,
`WithDisableKeepAlives` and `WithProxy` configure the client. HTTP
Attackers share one default client and its connection pool; `WithTimeout`
gives an Attacker its own copy of the client, `WithDisableKeepAlives` and
`WithProxy` its own transport, and `WithClient` a client of your own, which
those options then change.

Two switches, off by default, report protocol details as custom metrics of
the Attacker:

| Option | Metrics |
|---|---|
| `WithTimingMetrics(true)` | `dns_ms`, `connect_ms`, `tls_handshake_ms` (observed when the Attack looked up, connected or handshaked; not on a reused connection), `ttfb_ms` (from sending to the first response byte), in milliseconds |
| `WithTransferMetrics(true)` | `bytes_sent`, `bytes_received`: the bytes of the request and response bodies |

The names are the constants `ultron.HTTPMetricDNS` and so on.

## Results

The Report holds the whole Run: the verdict and every Threshold's result per
Stage, the events (Workers joining and leaving, warnings), the totals, every
Stage split into its Ramp and Steady segments (a row per Attacker, a row per
Step under it, custom metrics, Failure categories, Dropped), and the time
series. Outputs receive the Run as it goes:

| Output | |
|---|---|
| `ultron.NewConsoleOutput(w)` | progress every few seconds, a summary by Stage at the end |
| `ultron.NewJSONFileOutput(path)` | the final Report as JSON, with a format version (`ultron.DecodeReport` reads it back) |
| `ultron.NewPrometheusOutput()` | an `http.Handler` to mount at `/metrics` in the Controller's process |
| [`handler/influxdbv1`](handler/influxdbv1) | every time point to InfluxDB 1.x |

Your own Output implements `ultron.Output` (embed `ultron.NopOutput` for the
methods you do not need) and is added with `ultron.WithOutput`. Outputs run
on the Controller only, each on its own queue.

The quantiles default to p50, p90, p95, p99 and p99.9
(`ultron.WithQuantiles`); the report period to one second
(`ultron.WithReportInterval`); `ultron.WithLabels` attaches labels to the Run
for every Output.

## Performance

Measured on one 16-thread machine with an Attacker that does nothing:

| | v2 | v3 |
|---|---|---|
| 1 core | 3.92M Attacks/s | 7.09M Attacks/s |
| 16 cores | 0.81M Attacks/s | 43.88M Attacks/s |

With Attacks that take 100 ms, 80,000 Virtual Users on one node reach 795k
Attacks per second. The method, the machine and every combination are in
[docs/perf/v3.md](docs/perf/v3.md); `example/benchmark` reproduces them.

## Modules

Each module has its own tags: a sub-module gets a new version when it
changed, numbered like the core release it came with.

Module | Description
:--- | :---
`github.com/jacexh/ultron/v3` | The core, with the built-in HTTP Attacker and outputs
`github.com/jacexh/ultron/attacker/fastattacker/v3` | An HTTP Attacker on [fasthttp](https://github.com/valyala/fasthttp)
`github.com/jacexh/ultron/attacker/jsonrpc/v3` | A JSON-RPC 2.0 over HTTP Attacker
`github.com/jacexh/ultron/attacker/mqtt/v3` | MQTT publishers and subscribers on [paho](https://github.com/eclipse/paho.mqtt.golang)
`github.com/jacexh/ultron/handler/influxdbv1/v3` | An Output that writes the time series to InfluxDB 1.x

How the modules are versioned and tagged is in
[docs/release.md](docs/release.md). v2 is no longer developed; its code is
at the `v2.x` tags, the last being `v2.5.8`.

## Contributors
<a href="https://github.com/jacexh/ultron/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=jacexh/ultron" />
</a>

Made with [contrib.rocks](https://contrib.rocks).
