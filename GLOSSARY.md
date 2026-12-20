# Ultron

Ultron 是一个用 Go 代码编写脚本的分布式压测框架。本术语表定义 v3 的用词：每个概念只有一个英文规范名和一个固定的中文名。

## Language

### 压测动作

**Attacker**（攻击者）:
执行一种压测动作的对象，由用户用 Go 代码实现。
_Avoid_: 事务, Transaction

**Attack**（一次攻击）:
某个 Attacker 的一次执行，是统计和到达率的计数单位。一次 Attack 可以包含多次网络请求。
_Avoid_: 事务, Transaction, 请求（“请求”只指网络层的一次请求）

**Mix**（配比）:
一组带权重的 Attacker，决定各种 Attack 在总负载中所占的比例。
_Avoid_: Task, Workload, AttackerSet

**Step**（步骤）:
一次 Attack 内部被单独计量的一段，归属于所在的 Attacker。用户旅程写成一个包含多个 Step 的 Attacker。
_Avoid_: 子事务, sub-transaction, Scenario, 场景

### 负载

**Load Model**（负载模型）:
对“如何施加负载”的描述，分为 Closed Model 和 Open Model 两种。
_Avoid_: AttackStrategy, 压测策略

**Closed Model**（闭环模型）:
由并发的 Virtual User 数量决定负载的 Load Model；每个 Virtual User 完成一次 Attack 后才开始下一次。
_Avoid_: FixedConcurrentUsers

**Open Model**（开环模型）:
由 Arrival Rate 决定负载的 Load Model；新的 Attack 按计划发起，不等待之前的 Attack 完成。

**Concurrency**（并发数）:
同一时刻活跃的 Virtual User 数量，是 Closed Model 的输入，针对整个 Mix 而言。
_Avoid_: ConcurrentUsers, 并发用户数

**Virtual User**（虚拟用户，VU）:
一个独立、串行地执行 Attack 的执行单元。两种 Load Model 下的执行单元都叫 Virtual User。它存在于所在 Worker 的整个 Run 期间，跨 Stage 复用并保留自己的状态。
_Avoid_: Executor, Commander, ConcurrentUser, goroutine

**Arrival Rate**（到达率）:
计划每秒发起的 Attack 数，是 Open Model 的输入，针对整个 Mix 而言；Mix 的权重只决定其内部比例。
_Avoid_: 目标 TPS, target TPS

**Throughput**（吞吐量）:
实际每秒完成的 Attack 数，不论成败，是测量结果，单位写作 TPS。
_Avoid_: 把 TPS 当作术语

**Steady**（稳态）:
Stage 中 Ramp 结束之后、负载保持在目标水平的那一段。

**Think Time**（思考时间）:
一个 Virtual User 在两次 Attack 之间的等待时间。只存在于 Closed Model，是它的一个参数。
_Avoid_: Timer, wait time

**Ramp**（爬坡）:
Stage 开始时负载从上一个 Stage 结束时的水平线性过渡到本 Stage 目标水平的过程，升和降都用这个词。相邻 Stage 的 Load Model 种类不同时，从零开始。
_Avoid_: ramp-up period, 增压, 降压

### 计划

**Plan**（计划）:
一次完整的压测，由有序的 Stage 组成。

**Stage**（阶段）:
Plan 中的一段，由一个 Load Model 和 Exit Condition 定义。

**Exit Condition**（退出条件）:
结束一个 Stage 的条件：持续时长、完成的 Attack 次数，或两者中先满足的那个。

**Run**（一次运行）:
某个 Plan 的一次执行。同一个 Plan 可以有多个 Run，Report 和 Threshold 的判定都属于某一个 Run。

**Threshold**（阈值）:
对一个 Stage 的 Steady 段中某个指标的通过或失败判定条件。一个 Run 通过，当且仅当它正常跑完且所有 Threshold 都达标。

### 度量

**Result**（结果）:
一次 Attack 的结局，包含耗时和是否为 Failure。

**Failure**（失败）:
Attacker 返回了错误的那次 Attack。

**Failure Ratio**（失败率）:
Failure 占全部已完成 Attack 的比例。

**Dropped**（丢弃）:
Open Model 下到了计划时刻却没有发起的 Attack。它不是 Failure，不计入 Throughput 和 Failure Ratio。

**Service Time**（服务时间）:
一次 Attack 从实际发起到完成的耗时。

**Response Time**（响应时间）:
一次 Attack 从计划发起到完成的耗时，即 Service Time 加上发起前的等待。Closed Model 下与 Service Time 相等。
_Avoid_: 延迟, latency, duration

**Start Lag**（发起延迟）:
Open Model 下一次 Attack 的实际发起时刻晚于计划时刻的时长，即 Response Time 与 Service Time 之差。

**Report**（报告）:
一个 Run 的聚合统计，按 Stage 及其 Ramp 段、Steady 段切分，并附带时间序列。

### 节点

**Node**（节点）:
参与一次压测的一个进程，是 Controller 或 Worker。

**Controller**（控制节点）:
编排 Plan、向 Worker 分派负载并汇总 Report 的 Node。
_Avoid_: master

**Worker**（执行节点）:
运行 Virtual User、执行 Attack 并上报统计的 Node。
_Avoid_: slave

**Rebalance**（重新平衡）:
Run 进行中 Worker 加入或掉线时，Controller 把当前 Stage 的目标水平重新分给在线 Worker 的过程。

**Local**（单机模式）:
一个进程同时充当 Controller 和 Worker 的运行方式。
_Avoid_: LocalRunner
