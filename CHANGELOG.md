# ChangeLog

## v3.0.0 (unreleased)

A new major version, not compatible with v2: see
[Migrating from v2](docs/migrating-from-v2.md) and [the v3 spec](docs/spec/v3.md).
Each sub-module has its own tags, numbered like the core release it changed
in: see [Releasing](docs/release.md).

### Breaking changes

- Module paths end in `/v3`: `github.com/jacexh/ultron/v3`,
  `attacker/fastattacker/v3`, `attacker/jsonrpc/v3`, `attacker/mqtt/v3`,
  `handler/influxdbv1/v3`.
- `Task` becomes `Mix`; Plans are made of `Stage{Load, Exit, Thresholds}` with
  `ClosedModel` or `OpenModel` and `ExitAfter` / `ExitAfterAttacks`; timers,
  attack strategies and `V1StageConfig` are gone.
- The runners are replaced by `ultron.Run` (Local or Controller) and
  `ultron.RunWorker`. The library no longer calls `os.Exit`, catches signals,
  or reads `config.yml`, environment variables or flags.
- `SubscribeReport` becomes the `Output` interface; `SubscribeResult` and the
  per-Fire context storage are removed (`ultron.State` keeps state per
  Virtual User).
- Throughput counts every completed Attack, Failures included.
- The Controller–Worker protocol is `ultron.v3`; v3 and v2 nodes do not
  interoperate.
- Logging goes through `log/slog` instead of a global zap logger.
- `attacker/mqtt`: the client pools are gone. A `Connector` gives every
  Virtual User its own connection, kept in `ultron.State` and closed with
  it; `WithClient` shares one connected client.
- `attacker/jsonrpc`: a reply with a non-2xx status, or with neither `result`
  nor `error`, is a Failure; check functions always run.
- `attacker/fastattacker`: one request per Attack (fasthttp's retries are
  off), no cap on connections per host, and the Attack's deadline is obeyed.
- A Threshold with nothing to judge it on (no successful Attack for a
  quantile, no completed one for a Failure ratio, none planned for a Dropped
  ratio) is undecided, which fails the Run, instead of passed.

### Features

- Open Model with Dropped Attacks, Start Lag and Response Time; Closed and
  Open Model Stages mixed in one Plan, with linear Ramps.
- Report split by Stage and Ramp/Steady segment, with a time series;
  distributions as DDSketch with any quantile.
- `ultron.Step`, `ultron.Sleep`, `ultron.State`, `ultron.ErrSkip`, custom
  metrics (`Count`, `Observe`), Failure categories, Worker and Virtual User
  indexes.
- Thresholds, a verdict per Run and `ultron.ExitCode` for CI.
- Workers joining and leaving during a Run, with rebalancing; one-shot
  Workers and Controllers.
- Built-in console, JSON file and Prometheus outputs; InfluxDB 1.x output
  rewritten on the Output interface.
- The HTTP Attacker can report DNS, connect, TLS handshake and
  time-to-first-byte timings (`WithTimingMetrics`) and body bytes
  (`WithTransferMetrics`) as custom metrics.

### Fixes

- `WithTimeout`, `WithDisableKeepAlives` and `WithProxy` of the HTTP Attacker,
  and `WithTimeout` of fastattacker and jsonrpc, no longer change the client
  every other Attacker shares.
- Workers sharing an Open Model Stage take turns instead of starting their
  Attacks at the same moments.
- A segment no longer changes once it is final: results reported later are
  left out, with a warning.
- `ultron.Sleep` in one goroutine of an Attack is no longer taken out of a
  Step running in another.
- The HTTP Attacker fails an Attack whose body cannot be read to its end
  when no check is set, and keeps the context a prepared request was made
  with.
- The Web interface marks the Workers warned about for their Start Lag.

## v2.5.1

### Features

- implement attacker for MQTT protocol v3.1.1

## v2.5.0

- Bump up Go version to 1.18

## v2.4.5

- Convert the type of `ultron_attacker_failures_total` and `ultron_attacker_requests_total` to [Counter](https://prometheus.io/docs/concepts/metric_types/#counter)

## v2.4.2

- now you can change name, level, etc. of log file via an external config file: `./config.yml`
## v2.4.1

- make `Influxdbv1Handler` as independent module, path: `github.com/wosai/ultron/handler/influxdbv1/v2`
## v2.4.0

- add `executorSharedContext` to carry fire-scoped values
- change method signature of `HTTPPrepareFunc`
- change method signature of `HTTPCheckFunc`

## v2.3.2

- `fastattacker`作为独立的module，路径为`github.com/wosai/ultron/attacker/fastattacker/v2`
- 添加`jsonrpc`的Attacker实现，module path: `github.com/wosai/ultron/attacker/jsonrpc/v2`
- change method signature of `NewHTTPAttacker`

## v2.2.1

- 修复在Slave停止Plan时当处于RampUp阶段会出现的数据竞争问题

## v2.2.0

- 修改InfluxDBV1Handler的接口设计
- 修改统计对象中的部分字段名称
- 修复前端各类安全漏洞
- 前端界面处于稳定可用状态
- 忽略在阶段切换过程中、进程被终止时产生的`context.Canceled`错误
- 调整`AttackerStrategy`接口定义

## v2.1.2

- 修复了写入influxdb数据异常的问题
## v2.1.1

- 修复写入InfluxDB时锁未释放的问题
- 后端以json格式暴露prometheus metric
- 修复无法正确生成加压策略的问题
- 前端优化一堆问题

## v2.1.0

- 添加Web Portal
- 接入Prometheus

## v2.0.2

- 放弃Nested Module

## v2.0.0

- 重写了整个项目，对各种可扩展对象进行了抽象
- 2.0中有且仅有分布式执行模式
- 新增`Plan`对象，这样来2.0就可以支持多`Plan`的串行执行
- 优化了终端下报告的展示效果

## v1.6.0

- 项目地址从`github.com/qastub/ultron` 迁移到 `github.com/wosai/ultron`