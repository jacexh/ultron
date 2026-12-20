# Migrating from v2 to v3

v3 is a new major version. Its public API and the protocol between nodes are
not compatible with v2: a v3 Controller does not talk to v2 Workers, and
there is no compatibility layer. Your `Attacker` implementations carry over
unchanged; the code around them (building the Task, the Plan and the
runners) is rewritten with the mapping below.

The design and the reasons behind it are in [the v3 spec](spec/v3.md), §10
in particular; the vocabulary is in [GLOSSARY.md](../GLOSSARY.md).

## Modules

| v2 | v3 |
|---|---|
| `github.com/wosai/ultron/v2` | `github.com/jacexh/ultron/v3` (package name still `ultron`) |
| `github.com/wosai/ultron/attacker/fastattacker/v2` | `github.com/jacexh/ultron/attacker/fastattacker/v3` |
| `github.com/wosai/ultron/attacker/jsonrpc/v2` | `github.com/jacexh/ultron/attacker/jsonrpc/v3` |
| `github.com/wosai/ultron/attacker/mqtt/v2` | `github.com/jacexh/ultron/attacker/mqtt/v3` |
| `github.com/wosai/ultron/handler/influxdbv1/v2` | `github.com/jacexh/ultron/handler/influxdbv1/v3`, rewritten as an Output |
| `cmd/ultron` (the stock master) | removed: write a `main` (see [`example/controller`](../example/controller)) |

A v3 sub-module gets a new version when it changed, numbered like the core
release it came with (see [Releasing](release.md)). v2
is no longer developed: its code stays at the `v2.x` tags, the last being
`v2.5.8`.

## Before and after

v2, Local:

```go
task := ultron.NewTask()
task.Add(attacker, 1)

plan := ultron.NewPlan("homepage")
plan.AddStages(&ultron.V1StageConfig{
	Duration:        10 * time.Minute,
	ConcurrentUsers: 200,
	RampUpPeriod:    10, // seconds
	MinWait:         100 * time.Millisecond,
	MaxWait:         100 * time.Millisecond,
})

runner := ultron.NewLocalRunner()
runner.Assign(task)
if err := runner.Launch(); err != nil {
	panic(err)
}
if err := runner.StartPlan(plan); err != nil {
	panic(err)
}
select {} // the library calls os.Exit on SIGINT
```

v3:

```go
mix := ultron.NewMix()
mix.Add(attacker, 1)

plan := ultron.NewPlan("homepage")
plan.AddStages(ultron.Stage{
	Load: ultron.ClosedModel{Concurrency: 200, Ramp: 10 * time.Second, ThinkTime: 100 * time.Millisecond},
	Exit: ultron.ExitAfter(10 * time.Minute),
})

ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
defer stop()
report, err := ultron.Run(ctx, plan,
	ultron.WithMix(mix),
	ultron.WithOutput(ultron.NewConsoleOutput(os.Stdout)),
)
os.Exit(ultron.ExitCode(report, err))
```

## Public API of v2 and its v3 counterpart

### Attackers

| v2 | v3 |
|---|---|
| `Attacker` (`Name() string`, `Fire(ctx) error`) | unchanged |
| `NewHTTPAttacker`, `HTTPAttacker.Apply`, `HTTPAttackerOption` | unchanged |
| `HTTPPrepareFunc`, `HTTPCheckFunc`, `CheckHTTPStatusCode` | unchanged |
| `WithClient`, `WithPrepareFunc`, `WithCheckFuncs` | unchanged |
| `WithTimeout`, `WithDisableKeepAlives`, `WithProxy` | unchanged, except that they no longer change the default client shared by every other HTTP Attacker |
| – | new: `WithTimingMetrics(true)` (DNS, connect, TLS handshake, time to first byte) and `WithTransferMetrics(true)` (body bytes sent and received), reported as custom metrics of the Attacker; off by default |
| fastattacker: every exported name | unchanged, under the `/v3` module path. Behaviour: each Attack sends its request once (fasthttp's five attempts for an idempotent request are off, also on a client given with `WithClient` that leaves `MaxIdemponentCallAttempts` unset); the deadline of ctx (`Plan.SetAttackTimeout`) bounds the request and fails the Attack; the default client no longer limits the connections per host to 1000; `WithClient(nil)` is ignored; `WithTimeout` no longer changes the client shared by the other Attackers |
| jsonrpc: every exported name | unchanged, under the `/v3` module path; new: `StatusError`. Behaviour: a reply whose HTTP status is not 2xx is a Failure (the JSON-RPC error of its body if it has one, a `*StatusError` otherwise), and so is a reply with neither result nor error; the `CheckFunc`s run without an `UnmarshalFunc` too, and then receive the result as a `json.RawMessage`; the connection is kept whatever the reply; `WithTimeout` no longer changes the client shared by the other Attackers |
| mqtt: `MQTTClientPool`, `WithMQTTClientPool`, `NewDynamicClientPool`, `NewFixedNumberClientPool` | `NewConnector(opts)` and `WithConnector(c)`: each Virtual User has its own connection, opened in its first Attack (the time is not counted, and ctx bounds it) and closed when the Virtual User is discarded. `NewConnector` returns an error rather than panicking, connects nothing itself, and leaves the caller's `ClientOptions` unchanged |
| mqtt: `NewSingleClientPool(opts)` | `WithClient(client)` with a client you connected: every Virtual User works on that one connection, and you disconnect it after the Run |
| mqtt: the other exported names | unchanged, under the `/v3` module path. `RoundTripTopics()` without topics fails the Attacks instead of panicking |

### Task, Plan, Stage

| v2 | v3 |
|---|---|
| `Task`, `NewTask()`, `Task.Add(attacker, weight)` | `Mix`, `NewMix()`, `Mix.Add(attacker, weight)` |
| `Task.PickUp()` | removed (internal) |
| `Plan` (interface), `NewPlan(name)`, `AddStages`, `Stages`, `Name` | `*Plan`, `NewPlan(name)`, `AddStages(...Stage)`, `Stages()`, `Name()` |
| `Plan.Current()`, `Plan.Status()`, `PlanStatus`, `StatusReady`, `StatusRunning`, `StatusFinished`, `StatusInterrupted` | removed: a Plan is a description only. The state of a Run is in its `Report` (`EndReason`, `Verdict`, `Report.Current()` for the latest time point); Outputs receive it while it runs |
| `ErrPlanClosed` | removed: a Plan can be run again |
| `Stage` (interface), `BuildStage().WithTimer(...).WithExitConditions(...).WithAttackStrategy(...)` | `Stage{Load: ..., Exit: ..., Thresholds: ...}` |
| `V1StageConfig{Duration, Requests, ConcurrentUsers, RampUpPeriod, MinWait, MaxWait}` | `Stage{Load: ClosedModel{Concurrency, Ramp, ThinkTime}, Exit: ExitAfter(d).Or(ExitAfterAttacks(n))}`; `RampUpPeriod` in seconds becomes `Ramp` as a `time.Duration` |
| `ExitConditions`, `UniversalExitConditions{Requests, Duration}` | `ExitCondition`: `ExitAfter(d)`, `ExitAfterAttacks(n)`, `.Or(...)`; whichever comes first. The duration includes the Ramp |
| `AttackStrategy`, `AttackStrategyCommander`, `RampUpStep` | removed: the Load Models are a closed set, `ClosedModel` and `OpenModel` |
| `FixedConcurrentUsers{ConcurrentUsers, RampUpPeriod}` | `ClosedModel{Concurrency, Ramp}` |
| – | new: `OpenModel{ArrivalRate, Ramp, MaxVirtualUsers}` |
| `Timer`, `NonstopTimer` | `ClosedModel.ThinkTime` (zero: no wait) |
| `UniformRandomTimer{MinWait, MaxWait}`, `GaussianRandomTimer` | `ThinkTime` is a fixed wait. For a random one, set no Think Time and end `Fire` with `ultron.Sleep(ctx, randomDuration())`: the time in `ultron.Sleep` does not count towards the Service Time |
| – | new: `Plan.SetAttackTimeout(d)`; Thresholds (`Plan.Threshold`, `For`, `ForAll`, `NoWarnings`, `Custom`) and `ExitCode` |

### Runners

| v2 | v3 |
|---|---|
| `LocalRunner`, `NewLocalRunner()`, `Launch()`, `Assign(task)`, `StartPlan(plan)` | `ultron.Run(ctx, plan, ultron.WithMix(mix))`: blocks until the Run is over and returns the Report. Local runs a Controller and a Worker in-process, the same way as distributed |
| `StopPlan()` | cancel `ctx`: the Run is aborted |
| `MasterRunner`, `NewMasterRunner()`, `Launch(grpcServerOptions...)`, `StartPlan`, `StopPlan` | Controller, one-shot: `ultron.Run(ctx, plan, ultron.WithListener(lis), ultron.WithServerOptions(...))`, with `WithExpectedWorkers`, `WithMinWorkers`, `WithWorkerWaitTimeout`. Resident (takes Plans over REST or the Web UI): `ctl, err := ultron.NewController(defaultPlan, opts...)`, then `ctl.Serve(ctx)`; `*ultron.Controller` is an `http.Handler` you mount on your own `http.Server` (see [`example/resident`](../example/resident)) |
| `SlaveRunner`, `NewSlaveRunner()`, `Assign(task)`, `Connect(addr, dialOptions...)` | Worker: `ultron.RunWorker(ctx, mix, ultron.WithControllerAddress(addr), ultron.WithDialOptions(...))`; it blocks, and reconnects when the connection breaks. `WithOneShot()` makes it return once its Run is over; `WithWorkerName` sets its display name |
| `SlaveAgent` | `WorkerStatus` in `Report.Workers` |
| `KeyPlan`, `KeyAttacker` | removed |

### Results

| v2 | v3 |
|---|---|
| `SubscribeReport(...ReportHandleFunc)`, `ReportHandleFunc` | the Output interface: implement `ultron.Output` (embed `ultron.NopOutput`) and pass it with `ultron.WithOutput`. It receives the start of the Run, every time point, every event and the final Report |
| `SubscribeResult(...ResultHandleFunc)`, `ResultHandleFunc` | removed: results are aggregated where they are recorded. To see every result, wrap your Attacker in one that records what its `Fire` returns |
| `statistics.SummaryReport` (cumulative over the whole Run) | `Report`: split by Stage and by its Ramp and Steady segments, plus totals and a time series |
| `statistics.AttackReport` | `AttackerReport` (one row per Attacker, `StepReport` per Step, `MetricReport` per custom metric) |
| `statistics.AttackResult`, `AttackStatistician`, `StatisticianGroup`, `Tag` | removed (internal); run labels: `ultron.WithLabels` |
| Throughput (TPS) of the successful requests | Throughput counts every completed Attack, successful or not |
| Duration quantiles of the successful requests only | Separate distributions of the successful Attacks and the Failures (`ServiceTime`, `FailureServiceTime`), plus `ResponseTime` under the Open Model; `Distribution.Quantile(q)` for any quantile |
| Console table printed by the library | `ultron.NewConsoleOutput(w)` |
| Prometheus metrics at `/metrics` of the master's HTTP server | `ultron.NewPrometheusOutput()`, an `http.Handler` you mount; the metric names changed (see its documentation) |
| `/metrics.json` | `ultron.NewJSONFileOutput(path)` writes the final Report as JSON; `ultron.EncodeReport` and `DecodeReport` |
| influxdbv1: `NewInfluxDBV1Handler()`, `Apply`, `HandleReport()`, `HandleResult(samplingRate)`, `WithDatabase`, `WithMeasurementReport`, `WithMeasurementResult`, `WithHTTPClient(url, user, password)`, `WithUDPClient`, `WithBufferSize` | `influxdbv1.New(addr, opts...)` returns an Output: `WithDatabase`, `WithRetentionPolicy`, `WithMeasurement`, `WithCredentials(user, password)`, `WithHTTPClient(*http.Client)`. It writes one line per Attacker per time point; individual results and UDP are gone. `New` refuses an address without host and an empty measurement; in names, a backslash becomes a slash and a control character a space, as the line protocol cannot carry them |

### Inside `Fire`

| v2 | v3 |
|---|---|
| `AllocateStorageInContext`, `StoreInContext`, `FromContext`, `ClearStorageInContext` (storage for one `Fire` call) | for values within one Attack, local variables or `context.WithValue`. For state that lasts, `ultron.State[T](ctx, init)`: one value per Virtual User and type, kept across Attacks and Stages for the whole Run, closed with its `Close() error` method if it has one |
| – | new: `ultron.Step`, `ultron.Sleep`, `ultron.Count`, `ultron.Observe`, `ultron.ErrSkip`, `ultron.WorkerIndex`, `ultron.VirtualUserIndex`, `FailureCategorizer` |

### Process, configuration and logging

| v2 | v3 |
|---|---|
| `os.Exit` called by the library (on SIGINT, on errors) | never: `Run` and `RunWorker` return, and your `main` decides. `ultron.ExitCode(report, err)` gives 0, 1 or 2 |
| SIGINT/SIGTERM caught by the library | the library installs no signal handler: use `signal.NotifyContext` and pass the `ctx` |
| `config.yml` in the working directory, environment variables, command-line flags read at import time | none read: everything is a Go option. Parse your own flags or environment if you want them |
| `Option`, `ServerOption`, `LoggerOption` | removed; see the table below |
| `Logger` (a global `*zap.Logger`, rotated to a file) | `log/slog`: ultron logs through the default logger; set it with `slog.SetDefault` |
| The embedded Web UI | rebuilt for v3, served by the resident Controller (`*ultron.Controller`) at `/` |
| The REST API (`POST /api/v1/plan`, ...) | redefined for v3, served by the resident Controller under `/api/v1/` and described by [`api/openapi.json`](../api/openapi.json): `GET /api/v1/run`, `POST /api/v1/run`, `POST /api/v1/run/stop`, ... |

## Environment variables, flags and `config.yml`

v2 loaded its configuration at import time from `config.yml`, then from
environment variables prefixed `ULTRON_`, then from command-line flags.
v3 reads none of them.

| v2 setting (`config.yml` / environment / flag) | Default | v3 |
|---|---|---|
| `server.grpc_addr` / `ULTRON_SERVER_GRPCADDR` / `-server-grpcaddr` | `:2021` | Controller: `ultron.WithListener(lis)` with `lis, err := net.Listen("tcp", ":2021")`. Worker: `ultron.WithControllerAddress("host:2021")` (v2 hard-wired `:2021` for the slave of a LocalRunner) |
| `server.http_addr` / `ULTRON_SERVER_HTTPADDR` / `-server-httpaddr` | `:2017` | The address of your own `http.Server` serving the resident Controller: `http.Server{Addr: ":2017", Handler: ctl}` with `ctl` from `ultron.NewController`; it serves the REST API, the Web UI and `/metrics`. For a one-shot Run, serve `ultron.NewPrometheusOutput()` (passed with `WithOutput`) on your own `http.Server` |
| `logger.level` / `ULTRON_LOGGER_LEVEL` / `-logger-level` | `info` | `slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))` |
| `logger.filename` / `ULTRON_LOGGER_FILENAME` / `-logger-filename` | none | an `slog` handler writing to the file you open |
| `logger.max_size`, `logger.max_backups` / `ULTRON_LOGGER_MAXSIZE`, `ULTRON_LOGGER_MAXBACKUPS` / `-logger-maxsize`, `-logger-maxbackups` | 100 MB, 30 | no rotation in ultron: use a rotating writer under your `slog` handler, or let the platform rotate |

Settings v2 did not expose, now Controller options: `WithReportInterval`,
`WithQuantiles`, `WithLabels`, `WithOutputTimeout`, `WithAbortTimeout`,
`WithFinalizeTimeout`, `WithCleanupTimeout`, `WithLateTolerance`,
`WithStartLagWarning`, `WithThresholdGracePeriod`, `WithStepLimit`,
`WithFailureCategoryLimit`, `WithMetricLimit`, `WithLossTimeout`. Workers
take theirs from the Controller.

## Behaviour that changed

- **Figures by Stage.** v2 accumulated the whole Run. v3 splits every Stage
  into its Ramp and Steady segments, and the Steady segment gives the main
  figures and is what Thresholds judge.
- **Throughput and Failures.** Throughput counts every completed Attack,
  Failures included. Failures have their own duration distribution.
- **Waits inside `Fire`.** Time spent in `ultron.Sleep` is not counted
  towards the Service Time of the Attack or of its Steps; time spent in
  `time.Sleep`, or any other wait, is. Replace the `time.Sleep` calls of your
  user journeys with `ultron.Sleep`, which also returns at once when the Run
  is aborted.
- **Stopping.** At the end of a Stage, or when the load goes down, Attacks in
  progress complete and count. When the Run is aborted (`ctx` cancelled, a
  Threshold with `AbortOnFail`, too few Workers), their `ctx` is cancelled:
  `Fire` should return promptly when its `ctx` ends; those Attacks are
  counted as cancelled, not as Failures.
- **Workers come and go.** A Worker that loses its Controller stops its load
  and reconnects as a new Worker, with a new, larger Worker index; the
  Controller rebalances the load. Data split by Worker index must leave room
  for those larger indexes (see [Test data](../README.md#test-data)).
- **One Mix for the whole cluster.** Every Worker of a Run must register the
  same Attacker names and weights; the Controller rejects the others. The
  Controller never sends a Mix: it is compiled into the Workers.
- **Exit code.** `ultron.ExitCode` gives 0 when every Threshold passed, 1
  when one failed, 2 when the Run was aborted or could not run.
