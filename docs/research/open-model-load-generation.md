# 调研：同类工具的开环（按到达率）负载模型

- 调研日期：2026-12-19
- 对应票据：`.scratch/ultron-v3-spec/issues/04-research-open-model.md`
- 范围：k6、Gatling、Locust（含 locust-plugins）、wrk2、vegeta 如何实现按到达率发压，尤其是分布式下的做法。
- 本文只陈述事实与取舍，不给出设计建议。

## 调研方法与来源版本

每条结论都指向一手来源：工具的官方文档源文件，或固定到 commit 的源码。源码基于以下 commit（2026-12-19 浅克隆的默认分支）：

| 工具 | 仓库 | commit |
| --- | --- | --- |
| k6（`internal/build` 中版本号为 2.4.0） | https://github.com/grafana/k6 | `e6d70bbfca75e2a7cb776466ce2242e3260c9f08` |
| k6 文档（`next` 目录） | https://github.com/grafana/k6-docs | `main` 分支 |
| Gatling | https://github.com/gatling/gatling | `9fdf7b47f223145a71bfde233dbb8904cc4193e7` |
| Gatling 文档 | https://github.com/gatling/gatling.io-doc | `main` 分支 |
| Locust | https://github.com/locustio/locust | `95cad0ba06979bcaacdcfd595d3bcc7c0567b601` |
| locust-plugins | https://github.com/SvenskaSpel/locust-plugins | `master` 分支 |
| wrk2 | https://github.com/giltene/wrk2 | `44a94c17d8e6a0bac8559b53da76848e430cb7a7` |
| vegeta | https://github.com/tsenart/vegeta | `a5dcbf48acd83383d3687c3634ce067a54b06983` |
| HdrHistogram（Gil Tene） | https://github.com/HdrHistogram/HdrHistogram | `master` 分支 README |

文中凡是"由源码推断"而非来源直接陈述的内容都会标明。未能核实的内容集中列在文末。

## ultron 现状（对照基线）

- 只有闭环模型。`FixedConcurrentUsers` 描述并发用户数与爬坡周期，`spawn` 把爬坡折算成一组 `RampUpStep{N, Interval}`（`strategy.go:88-128`）。
- 每个 `fcuExecutor` 是一个 goroutine，循环执行"取 `Attacker` → `Fire` → 上报结果 → `Timer.Sleep()`"，上一次请求返回后才发下一次（`strategy.go:346-385`）。
- 耗时起点是 `Fire` 调用前的 `time.Now()`（`strategy.go:369-374`），即实际发出时刻。
- 分布式切分：`slaveSupervisor.NextStage` 在阶段开始时对当前 slave 列表取快照，调用 `strategy.Split(len(slaves))`，把每份策略下发给一个 slave（`supervisor.go:314-349`）。`FixedConcurrentUsers.Split` 把并发数整除后将余数逐一加到前几份（`strategy.go:147-164`）。阶段中途节点数变化不会触发重新切分。

## 背景概念：coordinated omission

Gil Tene 在 wrk2 README 中的表述：

- 传统做法把延迟定义为"从发出请求首字节到收到完整响应"。由于每个连接要等到收到响应才发下一个请求，高延迟的响应会让发压器与被测系统"协同"，避开高延迟时段的测量，这就是 coordinated omission。（[wrk2 README 末尾关于延迟测量技术的说明](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/README.md)）
- 修正手段有三类：（1）已知期望间隔时在直方图里事后补偿，HdrHistogram 提供了这个能力；（2）完全异步、不等响应就发下一个请求，但 README 指出这通常只适用于非阻塞协议或一连接一请求的负载；（3）wrk2 采用的做法：恒定吞吐发压，并且延迟从"按计划本应发出的时刻"起算。（同上）
- README 注明第三种做法可推广到变速率，但需要一个能给出每个请求计划开始时间的"模型或计划"；恒定速率下这个模型很简单，变速率或随机到达则需要更详细的模型和一些内存。（同上）
- HdrHistogram 的事后补偿：记录值时提供 `expectedIntervalBetweenValueSamples`，当记录值大于期望间隔时，自动补入一串按间隔递减的值。README 的例子是每 10ms 采样一次、系统停顿 100 秒，未修正时约 99.99% 的结果在 1ms 以内，修正后只有约 50%。（[HdrHistogram README，"Corrected vs. Raw value recording calls"](https://github.com/HdrHistogram/HdrHistogram/blob/master/README.md)）

k6 文档把同一问题描述为闭环模型的缺点：响应变慢会让迭代变长，新迭代的到达率随之下降，"在一些测试文献中这被称为 coordinated omission"。（[k6 docs: open-vs-closed](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/concepts/open-vs-closed.md)）

## 各工具做法

### k6

**模型与配置**

- 两个开环执行器：`constant-arrival-rate` 与 `ramping-arrival-rate`。配置项为 `rate`（或 `startRate` + `stages`）、`timeUnit`（默认 `1s`）、`preAllocatedVUs`（必填）、`maxVUs`（不填则等于 `preAllocatedVUs`）。（[constant_arrival_rate.go:34-46](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/constant_arrival_rate.go#L34-L46)、[ramping-arrival-rate 文档选项表](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/executors/ramping-arrival-rate.md)）
- 到达的单位是"迭代"（一次脚本函数执行），不是单个请求。每个迭代需要一个 VU 来跑，一个 VU 同一时刻只能跑一个迭代。（[arrival-rate-vu-allocation 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/concepts/arrival-rate-vu-allocation.md)）

**到达率调度**

- 恒定速率：单个调度 goroutine 加一个 `time.Timer`。第 `gi` 个迭代的计划时刻是 `未缩放的周期 × gi`，每轮用 `计划时刻 - 已过时间` 重置定时器。计划时刻按绝对时间表计算，不是在上一次触发的基础上累加，所以定时器的迟到不会累积。（[constant_arrival_rate.go:316-333](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/constant_arrival_rate.go#L316-L333)）
- 变速率：`cal()` 在独立 goroutine 里对速率曲线做积分，逐个算出每个迭代相对起点的时间偏移，经一个容量为 10 的 channel 提前喂给调度循环；调度循环同样按绝对时刻等待。即"惰性生成的预计算时间表"。（[ramping_arrival_rate.go:234-292](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/ramping_arrival_rate.go#L234-L292)、[同文件 465-490](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/ramping_arrival_rate.go#L465-L490)）
- 迭代在 `timeUnit` 内均匀分布，不是整批同时发出。（[ramping-arrival-rate 文档的 note](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/executors/ramping-arrival-rate.md)）
- 没有令牌桶，也没有泊松等随机到达选项（在上述两个执行器源码中未见）。

**执行单元不够用时**

- 到点后调用 `vusPool.TryRunIteration()`，它对一个无缓冲 channel 做非阻塞发送：有空闲 VU 在等就成功，否则立即返回 false。（[ramping_arrival_rate.go:547-558](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/ramping_arrival_rate.go#L547-L558)）
- 失败时该迭代被丢弃并给 `dropped_iterations` 计数器加 1，不排队、不补发。源码注释："consider this iteration dropped - we aren't going to try to recover it"。（[constant_arrival_rate.go:333-348](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/constant_arrival_rate.go#L333-L348)）
- 若 `maxVUs > preAllocatedVUs`，丢弃的同时会非阻塞地请求后台 goroutine 初始化一个新 VU；同一时刻只会有一个 VU 在初始化；触发扩容的那次迭代本身仍然被丢弃。达到 `maxVUs` 后只打一次 "Insufficient VUs" 警告并持续丢弃。（[constant_arrival_rate.go:291-304、350-363](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/constant_arrival_rate.go#L291-L363)）
- 文档给出的 VU 估算式：`preAllocatedVUs = [median_iteration_duration * rate] + constant_for_variance`。文档同时说明多数情况下应避免使用 `maxVUs`，理由是运行中初始化 VU 有 CPU 和内存开销，"可能使发压机过载并使结果失真"。（[arrival-rate-vu-allocation 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/concepts/arrival-rate-vu-allocation.md)）
- 文档把 `dropped_iterations` 定位为可设阈值的信号：测试早期出现多半是 VU 分配不足，后期出现可能是被测系统性能下降。（[dropped-iterations 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/concepts/dropped-iterations.md)）

**延迟起算点**

- `http_req_duration` 等于 `http_req_sending + http_req_waiting + http_req_receiving`，不含 DNS 解析与建连时间；`iteration_duration` 是完成一次完整迭代的时间。两者都从实际开始时刻起算，没有"从计划时刻起算"的指标。（[metrics reference 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/metrics/reference.md)）
- k6 应对 coordinated omission 的方式是让迭代的开始与迭代耗时解耦，发不出去的迭代记为丢弃而不是推迟。因此延迟分布里不含排队等待，被测系统变慢的另一半信息体现在 `dropped_iterations` 上。（由上述源码与 [open-vs-closed 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/concepts/open-vs-closed.md) 推断）

**分布式切分**

- 开源 k6 没有内置的主从协调。切分靠两个启动参数：`--execution-segment`（本实例负责哪一段，如 `0:1/4`）和 `--execution-segment-sequence`（完整的分段序列，如 `0,1/4,1/2,1`），各实例互不重叠。（[k6 options reference，"Execution segment"](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/k6-options/reference.md)）
- 切分的是"全局迭代序号"而不是速率数值。条带化算法把全局序号 0,1,2,… 按各段长度比例、尽量拉开间距地分给各实例。例如 50%/25%/25% 三段分别拿到序号 `0,2,4,…`、`1,5,9,…`、`3,7,11,…`。（[execution_segment.go:519-547 与 662-708 的注释](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/execution_segment.go#L519-L708)）
- 每个实例用**未缩放的全局周期**乘以自己拿到的全局序号得到触发时刻（[constant_arrival_rate.go:316-329](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/constant_arrival_rate.go#L316-L329)）。由此推断：若各实例同时启动，它们的触发时刻合起来就是单机时的那张均匀时间表，而不是每个实例各自以 1/N 速率、相位相同地发。
- `preAllocatedVUs` 与 `maxVUs` 用同一套条带偏移做整数缩放（`ScaleInt64`），各实例之和恒等于全局值，且随全局值增大单调不减。（[constant_arrival_rate.go:59-67](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/constant_arrival_rate.go#L59-L67)、[execution_segment.go:662-708](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/execution_segment.go#L662-L708)）
- k6-operator 按 `parallelism` 创建若干 pod，并"用 execution segments 在 pod 间切分负载"。（[running-distributed-tests 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/testing-guides/running-distributed-tests.md)）
- 节点数变化：分段是进程启动参数，源码与文档中没有运行期重新分段的机制。pod 中途失败时的行为，文档未说明（见文末）。

**爬坡表达**

- `startRate` 加 `stages: [{target, duration}, …]`，每段从上一段的目标速率线性变到本段 `target`；`timeUnit` 整个场景固定。（[ramping-arrival-rate 文档](https://github.com/grafana/k6-docs/blob/main/docs/sources/k6/next/using-k6/scenarios/executors/ramping-arrival-rate.md)）
- 线性段内第 i 个迭代的时刻由速率直线下方面积反解得到（一元二次方程求根）。（[ramping_arrival_rate.go:254-282](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/lib/executor/ramping_arrival_rate.go#L254-L282)）

### Gatling

**模型与配置**

- 开环（`injectOpen`）控制用户到达率，闭环（`injectClosed`）控制并发用户数，同一注入配置内不能混用。（[injection 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/injection/index.md)、[workload-models 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/testing-concepts/workload-models/index.md)）
- 到达的单位是"虚拟用户"：每个到达的用户完整执行一遍场景后结束。文档："虚拟用户结束的唯一方式是跑完它的场景"。（[injection 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/injection/index.md)）

**到达率调度**

- 预计算时间表，惰性生成。每个注入步骤产出一个 `Iterator[FiniteDuration]`，元素是每个用户相对起点的启动偏移；多个步骤首尾相接成一条 `UserStream`。（[UserStream.scala:30-37](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/open/UserStream.scala#L30-L37)）
- 时间表的粒度：先算出每一秒应注入的用户数，再用 `Shard.shards(users, 1000)` 把这一秒的用户摊到 1000 个毫秒格里。（[OpenInjectionStep.scala:42-91](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/open/OpenInjectionStep.scala#L42-L91)）
- `Injector` 每 1 秒 tick 一次，对开环注入每次取出未来 2 个 tick 窗口内到期的用户（注释 "inject one tick ahead"），逐个用 `eventLoop.schedule(delay)` 按毫秒延迟挂到 Netty 事件循环上。（[Injector.scala:33、63、99](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/Injector.scala#L33-L100)、[Workload.scala:58-78](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/Workload.scala#L58-L78)）
- 支持随机到达：`.randomized` 把恒定或线性变化的速率换成泊松过程（`PoissonOpenInjection`，带随机种子）。（[OpenInjectionStep.scala:117-124、184-191、257-287](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/open/OpenInjectionStep.scala#L117-L287)）

**执行单元不够用时**

- 没有"执行单元不够"这个概念。用户是事件循环上的一个 `Session` 加一条消息，不占线程；`scheduleUser` 中没有并发上限、没有丢弃分支、没有丢弃计数。（[Workload.scala:50-78](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/Workload.scala#L50-L78)）
- 文档对开环系统的描述："对并发用户数没有控制：即使应用已难以服务，用户仍不断到达"。被测系统变慢时并发用户数随之上涨，上限是发压机资源。（[workload-models 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/testing-concepts/workload-models/index.md)）
- 另有一个独立机制 `throttle`（`reachRps` / `jumpToRps` / `holdFor`），作用在请求级：它禁用所有 pause 并给吞吐封顶，只能压低、不能抬高。文档警告超出的流量"被推入一个无界队列，可能导致 OutOfMemoryError"，且目前只支持 HTTP 与 JMS、只建议用于单请求场景。（[simulation 文档，throttling 一节](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/simulation/index.md)）

**延迟起算点**

- 响应时间从"Gatling 尝试发送请求的那一刻"起算，包含 DNS 解析、TCP 建连、TLS 握手和 HTTP 往返，到收到完整响应或出错为止。（[timings 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/timings.md)）
- 开环下每个用户独立到达、互不等待，请求的发出不依赖其他用户的响应，属于 wrk2 README 所说的"完全异步"一类。但同一个用户在场景内的多个请求仍是串行的，后续请求的起点是它实际发出的时刻。（由上述来源推断）

**分布式切分**

- 开源版在所查源码中没有集群协调代码；`OpenInjectionProfile.scala` 里留有 `// [e]` 占位标记，分片实现不在开源仓库中。
- Gatling Enterprise：默认把注入配置分摊到所有发压机，每台产生相同的负载；可改为按位置设置权重百分比，总和须为 100%。（[injection 文档，"Disabling … load sharding"](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/injection/index.md)、[test-as-code 文档，"Weight distribution"](https://github.com/gatling/gatling.io-doc/blob/main/content/reference/run-tests/tests/test-as-code/index.md)）
- `noShard` 可关闭分片，此时每个节点都按原样执行完整的注入与节流配置；文档举的用例是只需一个用户去取鉴权 token 的前置场景，分片后只有一个节点会跑到这个用户。（[injection 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/injection/index.md)）
- 节点数变化：文档未说明运行中发压机增减的处理（见文末）。

**爬坡表达**

- 步骤序列，逐个执行：`nothingFor`、`atOnceUsers`、`rampUsers(n).during(d)`、`constantUsersPerSec(r).during(d)`、`rampUsersPerSec(r1).to(r2).during(d)`、`stressPeakUsers(n).during(d)`（Heaviside 阶跃函数的平滑近似）。速率可以是小数。（[injection 文档](https://github.com/gatling/gatling.io-doc/blob/main/content/concepts/injection/index.md)）
- 阶梯式辅助 DSL `incrementUsersPerSec`，可选 `separatedByRampsLasting` 与 `startingFrom`。（同上）
- 线性爬坡按秒离散：第 t 秒的用户数取速率直线在该秒的积分，小数部分结转到下一秒。（[OpenInjectionStep.scala:193-211](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-core/src/main/scala/io/gatling/core/controller/inject/open/OpenInjectionStep.scala#L193-L211)）

### Locust

**模型**

- 核心是闭环：负载由用户数与 `spawn_rate`（每秒启停多少用户）定义，没有按到达率的执行器。官方给出的恒定吞吐做法是 `wait_time` 函数。（[writing-a-locustfile 文档，wait_time 一节](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/docs/writing-a-locustfile.rst)）

**到达率调度**

- `constant_pacing(x)`：每个用户记录上次任务耗时，返回 `max(0, x - run_time)` 作为等待时间，使该用户相邻两次任务开始的间隔趋近 x 秒。`constant_throughput(r)` 是它的倒数形式。两者都是**每用户**的节拍，总吞吐等于用户数乘以每用户速率。（[wait_time.py:35-89](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/user/wait_time.py#L35-L89)）
- `poisson(rate)`：等待时间取自均值 `1/rate` 的指数分布。（[wait_time.py:91-115](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/user/wait_time.py#L91-L115)）
- 社区做法 locust-plugins 的 `constant_total_ips(ips)`：以进程内全局变量记录"上一次计划开始时刻"，每个用户领取下一个时刻 `_last_run + target_user_count / ips`；另用最近 20 秒的实际速率做至多 ±10% 的补偿。源码注释说目标是"整个 locust 实例"的每秒迭代数。（[locust-plugins wait_time.py](https://github.com/SvenskaSpel/locust-plugins/blob/master/locust_plugins/wait_time.py)）

**执行单元不够用时**

- 任务耗时超过节拍时等待时间为 0，下一次任务紧接着开始；落后的节拍不补发、不计数。（[wait_time.py:50-51、56-58](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/user/wait_time.py#L50-L58)）
- 文档明确："wait time 只能限制吞吐，不能为了达到目标而启动新的 User"。例子是 `constant_throughput(0.1)` 配 5000 个用户以达到每秒 500 次迭代，若任务迭代耗时超过 10 秒，吞吐就低于 500。上限就是用户数，由使用者按预期最坏耗时预先留够。（[writing-a-locustfile 文档](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/docs/writing-a-locustfile.rst)）
- 文档还指出等待发生在任务执行**之后**，所以爬坡速度快时可能在爬坡期间超过目标速率。（同上）
- `constant_total_ips` 落后时把 `_last_run` 重置为当前时刻（放弃追赶），并在爬坡结束后仍达不到目标时打一次警告，退出时再打一次汇总警告；没有计数指标。（[locust-plugins wait_time.py](https://github.com/SvenskaSpel/locust-plugins/blob/master/locust_plugins/wait_time.py)）

**延迟起算点**

- `HttpSession.request` 在实际发送前取 `time.perf_counter()`，响应返回后求差。延迟从实际发出起算，不含等待节拍的时间，也没有按计划时刻修正的选项。（[clients.py:199-202](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/clients.py#L199-L202)）

**分布式切分**

- master 切分的是**用户数**而不是速率。`UsersDispatcher` 把用户分派到各 worker，并在各次分派迭代之间等待，使全局 `spawn_rate` 得到遵守。（[dispatch.py，`UsersDispatcher` 类文档字符串](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/dispatch.py#L47-L68)）
- 每用户节拍（`constant_throughput`）下，总速率随用户数自然切分，无需额外协调。
- `constant_total_ips` 的状态是进程内全局变量，且 worker 上的 `target_user_count` 是该 worker 自己的用户数（[runners.py:1313](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/runners.py#L1313)）。由源码推断：分布式下每个 worker 进程各自追求 `ips`，总速率约为 `ips × worker 数`；这一点没有文档说明。
- 节点数变化：
  - master 每秒检查一次心跳，worker 的存活计数（初值 3）减到 0 以下即被标为 missing，从分派器中移除；最后一个 worker 丢失时测试停止。（[runners.py:58-61、929-952](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/runners.py#L58-L61)）
  - 只有开启 `--enable-rebalancing`（默认关闭，帮助文本标注 "Experimental"）时，worker 丢失后才会按原目标用户数重新分派。（[argument_parser.py:683-688](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/argument_parser.py#L683-L688)、[runners.py:944-949](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/runners.py#L944-L949)）
  - 新 worker 接入时分派器标记需要重平衡，并按"从 0 个用户重新分配到当前用户数"计算目标状态。（[dispatch.py:226-277](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/dispatch.py#L226-L277)）

**爬坡表达**

- 爬的是用户数：`spawn_rate`，或自定义 `LoadTestShape.tick()` 返回 `(user_count, spawn_rate)`，runner 约每秒调用一次。没有直接的到达率爬坡；配合每用户节拍时，到达率随用户数成比例变化。（[shape.py:58-66](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/shape.py#L58-L66)、[runners.py:346-379](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/runners.py#L346-L379)）

### wrk2

**到达率调度**

- 总速率 `-R` 先平均分给各线程，再平均分给线程内各连接，每条连接有自己的恒定速率。（[wrk.c:123-131、266-278](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/src/wrk.c#L123-L278)）
- 每条连接的时间表是隐式的：第 n 个请求的计划时刻为 `thread_start + n / throughput`，其中 n 是该连接已完成的请求数。未到点就在事件循环上挂一个毫秒级定时事件再试。（[wrk.c:433-472、596-612](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/src/wrk.c#L433-L612)）
- README 注明受操作系统 sleep 行为限制，延迟测量精度约为 ±1 毫秒。（[wrk2 README](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/README.md)）

**执行单元不够用时**

- 执行单元是连接，数量由 `-c` 固定，不扩容。每条连接要等响应回来才发下一个请求。（[wrk2 README](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/README.md)）
- 不丢弃。落后的请求仍按原计划时刻记账，等于在计划时间轴上隐式排队；落后的连接以 2 倍的单连接速率（`catch_up_throughput`）追赶，追上后恢复原速率。（[wrk.c:276、433-472](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/src/wrk.c#L276-L472)）
- 没有排队长度或落后量的上限配置，也没有丢弃计数。（在 `wrk.c` 中未见）

**延迟起算点**

- 延迟 = 响应到达时刻 − 计划发送时刻（`expected_latency_start = thread_start + complete_at_last_batch_start / throughput`），因此包含因落后而产生的等待。（[wrk.c:518-555](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/src/wrk.c#L518-L555)）
- 同时维护一份从实际发出时刻起算的"未修正"直方图，用 `--u_latency` 输出以便对比。README 的示例：被测进程被暂停 1.4 秒的一次运行中，修正后的 99 分位比未修正的大约 200 倍。（[wrk.c:557-558](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/src/wrk.c#L557-L558)、[wrk2 README](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/README.md)）

**分布式与爬坡**

- 单进程工具，没有分布式能力；只有恒定速率，没有爬坡。README 提到该技术可推广到变速率，但需要能给出每个请求计划时刻的模型。（[wrk2 README](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/README.md)）

### vegeta

**到达率调度**

- `Pacer` 接口：`Pace(elapsed, hits) (wait, stop)`，由已过时间和已发数量算出到下一次发送要等多久；另有 `Rate(elapsed)` 返回瞬时速率。（[pacer.go:9-20](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/pacer.go#L9-L20)）
- 单个调度 goroutine 循环执行"`Pace` → `time.Sleep(wait)` → 往 `ticks` channel 发一个信号"，worker goroutine 从 `ticks` 取信号后发请求。（[attack.go:446-513](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/attack.go#L446-L513)）
- `ConstantPacer` 按绝对时间表算：下一次的计划时刻是 `(hits+1) × interval`，等待时间为它减去已过时间；若已发数量少于按时间应发的数量，返回 0（"Running behind, send next hit immediately"），即落后时连续补发追赶。（[pacer.go:51-74](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/pacer.go#L51-L74)）

**执行单元不够用时**

- 初始 worker 数 `-workers` 默认 10，上限 `-max-workers` 默认 `math.MaxUint64`（实际无上限）。（[attack.go:50-53](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/attack.go#L50-L53)）
- 未达上限时：对 `ticks` 做非阻塞发送，若所有 worker 都在忙就立即新起一个 worker 再发。README："worker 的实际数量会在必要时增加以维持请求的速率，除非超过 `-max-workers`"。（[attack.go:488-501](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/attack.go#L488-L501)、[vegeta README，`-workers` 一节](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/README.md)）
- 达到上限后：调度 goroutine 阻塞在 `ticks` 上直到有 worker 空出来。不丢弃、不计数；之后 pacer 发现落后，会以 0 等待连续补发。（[attack.go:503-508](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/attack.go#L503-L508)、[pacer.go:59-63](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/pacer.go#L59-L63)）
- README 把 `-rate=0` 加 `-max-workers` 描述为模拟"固定数量的并发用户串行发请求"的方式，即同一套机制退化成闭环。（[vegeta README，`-rate` 一节](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/README.md)）

**延迟起算点**

- `Result.Timestamp` 在 worker 取到 tick 后、`hit()` 开头处取，`Latency = time.Since(Timestamp)`。延迟从实际开始发送起算，不是从计划时刻起算。（[attack.go:536-562](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/attack.go#L536-L562)）
- 由源码推断：默认的无上限 worker 下，调度不会被慢响应阻塞，请求按计划发出，实际时刻与计划时刻接近；一旦设置了有限的 `-max-workers` 且被打满，调度阻塞的那段等待不计入延迟。README 称 vegeta "避免了 Coordinated Omission"，依据是它链接的一条 PR 评论。（[vegeta README 特性列表](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/README.md)）

**分布式切分**

- 没有内置协调。README 的做法是手工把目标速率除以机器数，用 pdsh 在每台机器上各跑一份，结束后把结果文件收回来合并出报告，或让 Prometheus 抓取各实例。（[vegeta README，"Usage: Distributed attacks"](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/README.md)）
- 节点数在启动时人工确定，没有运行期调整的机制。

**爬坡表达**

- 库层面有 `LinearPacer{StartAt, Slope}`（速率线性增长）与 `SinePacer{Period, Mean, Amp, StartAt}`（正弦波动）；两者都通过对速率函数积分得到"到时刻 t 应发多少次"，再反推等待时间。使用者也可以自己实现 `Pacer`。（[pacer.go:140、176-201、253-285](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/pacer.go#L140-L285)）
- 命令行只暴露恒定速率 `-rate`；非恒定 pacer 仅在作为库使用时可用。（[attack.go（命令行）:30、96](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/attack.go#L30)、[flags.go:67](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/flags.go#L67)）

## 对比表

| 问题 | k6 | Gatling | Locust | wrk2 | vegeta |
| --- | --- | --- | --- | --- | --- |
| 到达的单位 | 迭代（一次脚本函数） | 虚拟用户（跑完整个场景） | 任务（每用户循环） | 单个 HTTP 请求 | 单个 HTTP 请求 |
| 到达率如何调度 | 单 goroutine 加定时器，按绝对时间表逐个触发；变速率时由积分公式惰性生成时刻，提前缓冲 10 个 | 预计算的启动偏移迭代器，毫秒粒度；每秒 tick 一次，提前一个 tick 把用户挂到事件循环 | 无全局调度；每用户用 `wait_time` 自调节拍。locust-plugins 用进程内共享的"上次计划时刻" | 每连接隐式时间表 `start + n/rate`，事件循环定时器，约 1ms 粒度 | `Pacer` 由已过时间与已发数量算等待；单 goroutine sleep 后发 tick |
| 随机到达 | 无 | `.randomized`（泊松） | `poisson()`（每用户） | 无 | 无内置，可自定义 `Pacer` |
| 执行单元不够时 | 丢弃该迭代，`dropped_iterations` 加 1；可后台逐个扩容 VU | 无此概念：用户数不设限，并发随被测系统变慢而上涨 | 等待时间归零，吞吐下降；不补发、不计数 | 不丢弃；按计划时刻隐式排队，以 2 倍速率追赶 | 未达上限就新起 worker；达上限后调度阻塞，随后连续补发追赶 |
| 上限如何配置 | `preAllocatedVUs`（必填）、`maxVUs`（默认等于前者） | 开环注入无上限配置；`throttle` 另行给请求吞吐封顶（超出部分进无界队列） | 用户数 | 连接数 `-c`，固定 | `-workers`（初始，默认 10）、`-max-workers`（默认无上限） |
| 过载的可见信号 | `dropped_iterations` 计数器，可设阈值；一次性警告日志 | 并发用户数上涨；无专门计数 | 无（locust-plugins 打警告日志） | 修正后延迟变大；`--u_latency` 可对比未修正值 | 无专门信号；实际速率低于目标 |
| 延迟起算点 | 实际发出（`http_req_duration` 不含 DNS 与建连） | 实际尝试发送（含 DNS、建连、TLS） | 实际发出 | **计划发送时刻** | 实际开始发送（worker 取到 tick 之后） |
| 应对 coordinated omission 的方式 | 到达与迭代耗时解耦；发不出的记为丢弃，不进延迟分布 | 用户独立到达、互不等待 | 无 | 恒定吞吐加按计划时刻计时 | 默认无上限 worker 使发送不被慢响应阻塞 |
| 分布式切分 | 启动参数指定分段；按全局迭代序号条带化，各实例在同一张全局时间表上取各自的序号；VU 数同法缩放 | 开源版无；Enterprise 默认各发压机均分，可按权重，可 `noShard` | master 切分用户数并保证全局 `spawn_rate`；速率不直接切分 | 无 | 无；手工把速率除以机器数 |
| 节点数变化 | 无运行期重新分段机制 | 文档未说明 | worker 丢失后摘除；`--enable-rebalancing`（实验性，默认关）时重新分派用户 | 不适用 | 不适用 |
| 爬坡表达 | `startRate` 加 `stages[{target, duration}]`，段内线性 | 步骤序列：`rampUsersPerSec(a).to(b).during(d)` 等，另有阶梯辅助 DSL 与 `stressPeakUsers` | 爬用户数：`spawn_rate` 或 `LoadTestShape.tick()` | 无 | 库内 `LinearPacer`、`SinePacer`；命令行仅恒定速率 |

## 取舍归纳

以下只归纳上述事实里呈现出的取舍，不指向任何选择。

**调度方式**

- 五个工具都没有用令牌桶。k6、Gatling、wrk2、vegeta 都以"绝对时间表"为基准（第 n 次到达的计划时刻由 n 直接算出），差别在于时间表是显式物化（Gatling 的偏移迭代器、k6 变速率的 `cal()`）还是由公式隐式给出（k6 恒定速率、wrk2、vegeta）。
- 绝对时间表使定时器的迟到不累积，也使"计划时刻"随时可得；wrk2 README 指出按计划时刻计时正依赖这一点。
- 单调度点（k6、vegeta 的单 goroutine）结构简单，速率上限受单 goroutine 的唤醒与 channel 传递开销约束；wrk2 把速率摊到每个连接各自调度，没有中心调度点，代价是每个连接的节拍相互独立。
- Gatling 以批为单位把到达事件提前挂到事件循环，中心调度点每秒只工作一次。

**过载时的三种去向**

- 丢弃并计数（k6）：延迟分布保持为"实际发出的请求"的分布，过载信息落在另一个指标上；读结果时需要同时看两个指标。
- 排队并把等待计入延迟（wrk2）：单一延迟指标就包含过载信息；落后量没有上界，持续过载时延迟随测试时长增长，且追赶阶段的实际发送速率高于目标。
- 扩容执行单元（vegeta 默认、Gatling、k6 的 `maxVUs`）：发送保持按计划进行，发压机的资源占用随被测系统变慢而上涨。k6 文档指出运行中扩容会干扰发压机并使结果失真；Gatling 文档对 `throttle` 的无界队列给出了 OOM 警告。
- vegeta 在有限 `-max-workers` 下属于"排队但不把等待计入延迟"，Locust 属于"既不补发也不计数"；这两种情形下过载都不会在结果里留下直接痕迹。

**延迟起算点**

- 只有 wrk2 从计划时刻起算。其余四个都从实际发出起算，依靠"发送不被响应阻塞"来避免 coordinated omission；这一前提在执行单元被打满时失效（vegeta 有限 worker、Locust 用户不足），k6 则在同一情形下改为丢弃。
- 从计划时刻起算要求每次到达都带着自己的计划时刻；到达单位是多请求的迭代或场景时（k6、Gatling），计划时刻只对其中第一个请求有直接意义。
- 各工具对建连耗时的处理不同：Gatling 计入，k6 的 `http_req_duration` 不计入。

**分布式切分**

- 切数值（vegeta 手工除、Gatling Enterprise 均分或按权重）：每个节点各自按 1/N 的速率独立调度，节点之间的相位关系不受控。
- 切序号（k6 条带化）：各节点共享同一张全局时间表，合起来与单机等价；前提是各节点起点对齐，且分段在启动时固定。同一机制也用于给整数（VU 数）做和恒等于全局值的稳定缩放。
- 切执行单元数（Locust）：速率是用户数的派生量，master 只需管用户数的分派与重平衡。
- 运行期节点数变化：五个工具里只有 Locust 有处理（摘除失联 worker；可选的、标注为实验性的重新分派）。其余要么没有协调者，要么分段在启动时固定。

**爬坡表达**

- 分段线性（k6 的 stages、Gatling 的步骤序列）是共同的基本形式；Gatling 另有阶梯辅助 DSL、瞬时注入和平滑阶跃。
- vegeta 把形状抽象成一个接口（给定已过时间与已发数量，返回等待时间），线性与正弦只是两个实现。
- Locust 的形状是"每秒回调一次返回目标用户数"，粒度为秒，爬的是用户数而非到达率。

## 未能从一手来源核实的内容

- **Gatling Enterprise 的分片算法与发压机中途失联的行为**：实现不在开源仓库中，文档只说明"默认均分、可设权重、可 `noShard`"。运行中发压机增减如何处理未找到说明。
- **k6-operator 在 pod 中途失败时的行为**：文档未描述。运行期不能重新分段这一点是由"分段为启动参数、源码中无重分段路径"推断的，没有找到官方的明确表述。Grafana Cloud k6 的内部协调方式未调研。
- **k6 文档的版本**：`grafana.com` 的渲染页面在本次调研环境中大多无法抓取，改读 `grafana/k6-docs` 仓库 `main` 分支的 `next` 目录源文件，可能与已发布的 `latest` 版本有细微出入。
- **k6 多实例的触发时刻合起来等价于单机时间表**：由源码推断（未缩放周期乘以全局条带序号），未找到文档直接陈述，也未实测；它还依赖各实例起点对齐。
- **Gil Tene 的演讲 "How NOT to Measure Latency"**：未直接查阅。本文关于 coordinated omission 的表述只取自他撰写的 wrk2 README 与 HdrHistogram README。
- **vegeta "避免 Coordinated Omission" 的依据**：README 链接的 PR 评论未查阅；本文对 vegeta 的判断全部来自源码。
- **locust-plugins `constant_total_ips` 在分布式下的总速率**：由源码推断为每个 worker 进程各自追求目标值，没有文档说明，也未实测。
- **Locust 新 worker 接入时的重平衡是否受 `--enable-rebalancing` 约束**：源码中 worker 丢失路径明确检查了该开关，新接入路径的条件不同（检查的是分派是否进行中与 runner 状态，并带有 "TODO: Test this situation" 注释），本文未做实测确认。
