# 调研：可合并的响应时间分布实现（Go 生态）

- 调研日期：2026-12-19
- 对应票据：`.scratch/ultron-v3-spec/issues/03-research-histogram.md`，供后续“直方图选型”决策使用
- 本文只陈述事实与取舍，**不给出选型结论**。
- 证据等级标注：
  - 【源码】直接读对应仓库源码得到，链接固定到调研时的 commit；
  - 【文档】库自己的 README / 规范 / 论文摘要；
  - 【实测】本文作者在本机跑的小基准（方法见 §6），只反映一台机器、一种数据分布；
  - 【推导】由前述事实算出来的，没有一手来源直接这么写。

## 1. 现状基线：ultron v2 的自研分桶

`pkg/statistics/statistics.go`：

- `findResponseBucket` 把 `time.Duration` 四舍五入到固定步长：≤100ms 步长 1ms，≤1s 步长 10ms，>1s 步长 100ms。即**分段的绝对误差**（±0.5ms / ±5ms / ±50ms）。【推导】折成相对误差：1ms 附近约 ±50%，100ms 处 ±0.5%，刚过 100ms 处 ±5%，刚过 1s 处 ±5%；亚毫秒延迟全部落进 0 或 1ms 桶，无法区分。
- 存储是 `map[time.Duration]uint64`，每次 `Record` 一次 map 写，外面套 `sync.Mutex`。
- `merge` 是逐桶相加，因桶边界全局固定，合并无损。
- `percentile` 每次把 map 的 key 排序后线性扫描，返回桶的 key（不插值）。
- 没有序列化格式上的差量概念；`min`/`max`/`sum` 另存为精确值。

这个结构本质上已经是“固定边界的稀疏直方图”，下面几类候选里 HdrHistogram、DDSketch、Prometheus 原生直方图都属同一族，区别在桶边界怎么定；t-digest 是另一族（质心聚类）。

## 2. 候选逐项

### 2.1 HdrHistogram — `github.com/HdrHistogram/hdrhistogram-go`

- **精度形式**：按“有效数字位数”量化，是**相对误差**型保证。README 原文：“Value precision is expressed as the number of significant digits in the value recording”【文档 [README](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/README.md)】。有效位数只能取 1–5，越界会被钳制【源码 [hdr.go `New`](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr.go#L95-L103)】。Java 版文档给的例子：3 位有效数字、量程 1 小时（微秒单位）时，1ms 以内分辨率 1μs，量程顶端分辨率 3.6s【文档 [JavaDoc](https://hdrhistogram.github.io/HdrHistogram/JavaDoc/org/HdrHistogram/Histogram.html)】。
- **取值范围**：`int64`，必须在构造时给定 `[lowestDiscernibleValue, highestTrackableValue]`；超出上限或为负时 `RecordValue` 返回 error、不记录【源码 [hdr.go `RecordValues`](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr.go#L400-L435)】。Go 版 `hdr.go` 中没有 Java 版那样的自动扩容（auto-resize）逻辑【源码：全文无 resize 相关代码】。
- **内存**：稠密版 `New` 一次性分配整个 `[]int64` 计数数组，与记录了多少无关。README：`New(1, 3600000000, 3)` 约 184 KB【文档 README “Packed histograms”】；【实测】同参数 `ByteSize()` = 188,484 B，2 位有效数字时 26,692 B。v1.4.0 新增 `PackedHistogram`，内存随非空桶数增长（README 表：10 桶 ~0.3KB，1600 桶 ~10KB），代价是记录变慢：“recording into an existing bucket is a binary search, and populating a new bucket is O(populated)”【文档 README】。
- **记录开销**：稠密版是位运算算下标 + 数组自增，无分配。【实测】约 5.5–5.9 ns/op；`PackedHistogram` 约 99 ns/op。
- **并发**：不带任何同步，“A Histogram provides no internal synchronization”【源码 [hdr.go 类型注释](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr.go#L33-L45)】。
- **合并**：`Merge(from) (dropped int64)`，实现是遍历对方非空桶再 `RecordValues`；超出接收方量程的计数被丢弃并通过返回值报告【源码 [hdr.go `Merge`](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr.go#L263-L280)】。【实测】两半分别记录后 `Merge`，与一次性记录的直方图 `Equals` 为 true（同参数下无损）。参数不同的两个直方图合并会重新量化。
- **序列化**：只支持 HdrHistogram V2 压缩格式（ZigZag LEB128 计数 + zlib `BestCompression` + base64），与 Java / C 实现互通【源码 [hdr_encoding.go](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr_encoding.go#L1-L146)】。另有 `Export()` 导出 `Snapshot{Counts []int64, ...}` 结构体可自行编码【源码 [hdr.go `Snapshot`](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr.go#L20-L31)】。【实测】100 万样本、3 位有效数字，`Encode` 输出 15,952 B（含 base64 膨胀）；2 位有效数字 3,352 B。编码要过一遍 zlib，不是零成本。
- **取差量**：Go 版**没有** `Subtract`（全仓非测试代码无此方法）；Java 版有 `AbstractHistogram.subtract`【源码 [AbstractHistogram.java](https://github.com/HdrHistogram/HdrHistogram/blob/master/src/main/java/org/HdrHistogram/AbstractHistogram.java)】。Go 版可行的两条路：(a) “记完即清”的区间直方图——`Reset()` 保留已分配数组，另有 `WindowedHistogram` 和区间日志 `HistogramLogWriter`；(b) 通过 `Export()` 拿到 `Counts` 自己逐桶相减【推导：桶下标全局固定，所以逐桶减在数学上成立，但库不提供】。
- **附带统计量**：`Min`/`Max`/`Mean`/`StdDev` 都是从桶里**近似**算的，注释写明 “approximate”【源码 [hdr.go `Max`/`Min`/`Mean`](https://github.com/HdrHistogram/hdrhistogram-go/blob/687f30397c26393c2e67e6bd3779e0bbd65d0471/hdr.go#L286-L330)】。要精确值需像 v2 现在这样另存。
- **协调遗漏修正**：自带 `RecordCorrectedValue(v, expectedInterval)`【源码 hdr.go】。
- **维护与许可**：MIT。最新 tag v1.4.0，最近提交 2026-10-08，过去 12 个月 34 个提交，未归档（GitHub API，2026-12-19 查询）。仓库 2020-09 从 `codahale/hdrhistogram` 迁入 HdrHistogram 组织【文档 README】。运行时无第三方依赖（go.mod 里的依赖只用于测试）。

### 2.2 DDSketch — `github.com/DataDog/sketches-go`

- **精度形式**：**相对误差**，且是对分位数值本身的形式化保证。README：“if the true value of the qth-quantile is `x` then DDSketch returns a value `y` such that `|x-y| / x < e`”【文档 [README](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/README.md)】。论文摘要称其为 “the first fully-mergeable, relative-error quantile sketching algorithm with formal guarantees”【文档 [arXiv:1908.10693](https://arxiv.org/abs/1908.10693)，PVLDB 12(12), 2019】。相对精度 `relativeAccuracy` 是任意浮点参数，不像 HDR 只能取整数位、Prometheus 只能取 2 的幂次根。
- **取值范围**：`float64`，支持负数与零（零附近单独一个 `zeroCount`）；无需预先声明量程【源码 [ddsketch.go `AddWithCount`](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/ddsketch.go#L119-L146)】。
- **可插拔的两层**【源码 [ddsketch/mapping](https://github.com/DataDog/sketches-go/tree/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/mapping)、[ddsketch/store](https://github.com/DataDog/sketches-go/tree/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/store)】：
  - 映射（值→桶下标）：`LogarithmicMapping`（内存最优，要算 `log`）、`LinearlyInterpolatedMapping`、`CubicallyInterpolatedMapping`（用浮点位表示取 log2 再插值，更快，桶数略多）。默认是 `LogarithmicMapping`。
  - 存储：`DenseStore`、`CollapsingLowestDenseStore` / `CollapsingHighestDenseStore`（限定最大桶数，超出后折叠最低/最高端的桶，**被折叠一端的分位数失去精度保证**）、`SparseStore`、`BufferedPaginatedStore`（默认；按 32 桶一页分配，不折叠、无内存上界）。
- **内存**：随非空桶数增长。README：值为秒时，`maxNumBins = 2048` 能覆盖 80 微秒到 1 年（1% 精度）【文档 README】。【实测】100 万样本（1μs–30s）：1% 精度 572 个桶、堆增量约 4.4 KB；0.1% 精度 4,458 个桶、约 43 KB。计数类型是 `float64`（支持加权 / `Reweight`），不是整数。
- **记录开销**：无分配。【实测】默认（对数映射 + 分页存储）约 22 ns/op；三次插值映射 + `DenseStore` 约 11 ns/op。
- **并发**：sketch 本身无锁无原子操作（`ddsketch/` 下除生成的 pb 代码外不引用 `sync`）【源码】。
- **合并**：`MergeWith` 要求双方 `IndexMapping` 相等，否则返回 error；然后逐桶相加【源码 [ddsketch.go `MergeWith`](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/ddsketch.go#L300-L310)】。非折叠存储下合并无损（【实测】两半合并后各分位数与一次性记录完全相等）；用了折叠存储则合并后同样可能折叠。另有 `DecodeAndMergeWith(bytes)`，可不经中间对象直接把序列化字节并进来。
- **序列化**：两套。(a) 自定义紧凑二进制 `Encode(b *[]byte, omitIndexMapping bool)`，“If the capacity of the provided []byte is large enough, Encode does not allocate”，可省略映射参数【源码 [ddsketch.go `Encode`](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/ddsketch.go#L366-L381)，格式说明在 [encoding/flag.go](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/encoding/flag.go)】；(b) protobuf（[ddsketch.proto](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/pb/ddsketch.proto)），与 Java / Python 实现共用。【实测】100 万样本：1% 精度 `Encode` 1,346 B、protobuf 8,024 B；0.1% 精度 `Encode` 9,012 B、protobuf 62,749 B。
- **取差量**：**没有减法 API**；`AddWithCount` 对负计数返回 `ErrNegativeCount`【源码】。可行路径同 HDR：`Clear()`（保留已分配内存）做“记完即清”的区间 sketch，或 `Copy()` 后自行处理。
- **附带统计量**：普通 `DDSketch` 的 count/sum/min/max 是近似的；另有 `DDSketchWithExactSummaryStatistics` 精确跟踪这四项，注释说明 add / merge “slightly more expensive”【源码 [ddsketch.go](https://github.com/DataDog/sketches-go/blob/5e1fce3d0df8ec9e77918c9a2c43c5c3936fbc0e/ddsketch/ddsketch.go#L535-L542)】。
- **维护与许可**：Apache-2.0。最新 tag v1.4.8，最近提交 2026-11-23，过去 12 个月 7 个提交，未归档。运行时依赖 `google.golang.org/protobuf`【源码 go.mod】。

### 2.3 Prometheus 原生直方图（Native Histogram）

它是一个**数据模型 + 线格式规范**，Go 里有两处实现，用途不同：

| | `prometheus/client_golang`（埋点端） | `prometheus/prometheus/model/histogram`（服务端数据结构） |
|---|---|---|
| 记录 | `Observe(float64)`，无锁原子操作 | 无 `Observe`，只是数据容器 |
| 合并 / 相减 | **无公开 API** | `FloatHistogram.Add` / `Sub`，不同 schema 时自动降到较低分辨率 |
| 序列化 | `Write(*dto.Metric)` → protobuf | 远程写 / TSDB chunk 编码 |
| 依赖体量 | 中等 | 很重：要引入整个 `github.com/prometheus/prometheus` 模块，其 go.mod 共 268 行 |

- **精度形式**：**相对误差**型，但分辨率只能取离散档位。规范：schema 取 -4..+8（另有 -53 表示自定义桶），桶上界为 `(2**2**-n)**i`，相邻桶边界比值为 `2^(2^-n)`【文档 [Native Histograms 规范](https://prometheus.io/docs/specs/native_histograms/)】。`client_golang` 通过 `NativeHistogramBucketFactor` 选 schema：1.1 → schema 3（每个 2 的幂内 8 个桶），最小因子约 1.00271（schema 8）【源码 [histogram.go 选项注释](https://github.com/prometheus/client_golang/blob/07a649b587de471c21cbd692ed2a9164a445ff9f/prometheus/histogram.go#L421-L452)】。【推导】若取桶的几何中点估值，最大相对误差为 (f−1)/(f+1)：schema 3 约 4.3%，schema 5 约 1.1%，schema 8 约 0.14%。规范没有以“相对误差 ≤ α”的形式给出保证；PromQL 在桶内用指数插值【文档 规范 “Interpolation within a bucket”】。
- **分位数计算**：`client_golang` **不提供**分位数查询；估算逻辑在 Prometheus 服务端的 `histogram_quantile`。在压测进程内出报告需要自己实现或引入服务端代码。
- **内存**：稀疏，随非空桶增长。`client_golang` 的稀疏桶放在 `sync.Map` 里（源码注释自称 “A dedicated data structure will likely be more efficient”），并且为实现无锁读写维护热/冷两份计数【源码 [histogram.go `histogramCounts`](https://github.com/prometheus/client_golang/blob/07a649b587de471c21cbd692ed2a9164a445ff9f/prometheus/histogram.go#L655-L725)】。【实测】100 万样本：schema 3 → 141 桶、堆增量约 14.5 KB；schema 5 → 544 桶、约 62 KB；schema 8 → 3,757 桶、约 413 KB。可用 `NativeHistogramMaxBucketNumber` 设上限，超限后的策略是整体重置、或加宽零桶、或降低分辨率【源码 同上选项注释 L464-L496】。
- **记录开销**：【实测】约 94–109 ns/op（单 goroutine）。原因是 `sync.Map` 查找 + 多次原子操作；换来的是 `Observe` **并发安全且无锁**，是四个候选里唯一自带并发安全的。
- **合并**：标准 schema 之间可合并，“The standard schemas are mergeable with each other”；不同 schema 合并时把高分辨率一方降到低分辨率（相邻桶两两合并）【文档 规范】。同 schema 合并无损，跨 schema 合并精度降到较低一方。`client_golang` 自身没有合并函数。
- **序列化**：protobuf（`io.prometheus.client.Histogram`，桶用 span + delta 编码）【源码 [client_model](https://github.com/prometheus/client_model)】。【实测】只含原生桶时：schema 3 → 410 B，schema 5 → 1,305 B，schema 8 → 8,329 B。
- **取差量**：`client_golang` 输出的是进程启动以来的**累计值**，没有差量或重置接口。减法在服务端：PromQL 支持直方图 `-`，结果标记为 gauge histogram，因为可能出现负桶【文档 规范 “Addition and subtraction”】；对应 `FloatHistogram.Sub`【源码 [float_histogram.go](https://github.com/prometheus/prometheus/blob/032e10b20723050d460ef9c273c4321e5af207b5/model/histogram/float_histogram.go#L552-L560)】。
- **附带统计量**：精确的 sum 与 count；**没有 min / max**。
- **成熟度**：Prometheus 服务端自 v2.40.0（2022-11）起实验性支持，“Starting with v3.8.0, native histograms are supported as a stable feature”【文档 规范】。但 `client_golang` 当前 master 的选项注释仍写着 “NOTE: Native Histograms are still an experimental feature. Their behavior might still change without a major version bump”【源码 [histogram.go L447-L451](https://github.com/prometheus/client_golang/blob/07a649b587de471c21cbd692ed2a9164a445ff9f/prometheus/histogram.go#L447-L451)】。
- **生态**：Prometheus 的 OTLP 接收端会把 OTel exponential histogram 转成原生直方图【文档 规范 “OTLP”】；k6 的 Prometheus remote-write 输出可把 Trend 映射成原生直方图（见 §3）。
- **维护与许可**：Apache-2.0。`client_golang` 最新 tag v1.25.0，最近提交 2026-12-17，非常活跃。ultron 根模块已经依赖 `client_golang v1.11.1`（早于原生直方图支持）。

### 2.4 t-digest 的 Go 实现

算法层面的共性：

- **精度形式**：不是值的相对或绝对误差，而是**秩（分位点 q）精度**，在两端尾部更高。论文摘要：“the method allows a quantile q to be computed with an accuracy relative to max(q, 1−q) rather than absolute accuracy as with most other methods”【文档 [arXiv:1902.04023](https://arxiv.org/abs/1902.04023)】。对返回的延迟值本身**没有误差上界**。DDSketch 论文摘要对这一类方法的评价：“rank error guarantees do not preclude arbitrarily large relative errors”【文档 arXiv:1908.10693】。【实测】在一个尾部有断层的分布上（0.1% 的样本在 1–30s，其余为中位 20ms 的对数正态，p99.9 正好落在断层处），`influxdata/tdigest` compression=100 的 p99.9 相对误差 357%，compression=1000 时 14.5%；同一数据上 HDR / DDSketch 的误差都在各自标称范围内。连续分布段上 t-digest 的误差很小（p50/p90 低于 0.03%）。
- **内存**：由 compression 参数决定质心数上限，与数据范围无关。
- **合并**：把对方质心当作加权样本重新聚类。论文摘要称可合并且 “with no loss in accuracy”；但合并结果不是确定性的桶相加，**不是按位无损**——【实测】两半合并后的分位数与一次性记录的结果不相等（两个实现都如此）。
- **取差量**：质心不能相减，算法上**不支持**；只能“记完即清”。

两个 Go 实现：

| | `github.com/influxdata/tdigest` | `github.com/caio/go-tdigest/v5` |
|---|---|---|
| 算法变体 | merging digest：先攒未处理缓冲，满了排序合并【源码 [tdigest.go](https://github.com/influxdata/tdigest/blob/fc98d27c9e8b76d13d346b596f82dbd3c271459c/tdigest.go#L78-L150)】 | 每次 `Add` 找最近质心并入；质心数超过 20×compression 时打乱重压缩【源码 [tdigest.go](https://github.com/caio/go-tdigest/blob/9f4547b08ddf621ffc3f07141d6923ebf54dbd5d/tdigest.go#L163-L260)】 |
| 默认 compression | 1000 | 100 |
| 内存 | `ByteSizeForCompression` = compression × 40 字节；【实测】c=100 约 21 KB，c=1000 约 194 KB | 【实测】c=100 约 27 KB（1,398 质心），c=1000 约 216 KB |
| 记录开销【实测】 | 115–130 ns/op（均摊，含周期性排序） | 约 413 ns/op |
| 合并 | `Merge` 仅在 master 上有；**最新 tag v0.0.1 没有 `Merge`**（只有 `AddCentroidList`） | `Merge`（随机顺序重新加入）、`MergeDestructive` |
| 随机性 | 无 | 合并 / 压缩依赖 RNG，默认全局 RNG，结果不可复现，除非传 `LocalRandomNumberGenerator(seed)` |
| 序列化 | **无**；只能通过 `Centroids()` 取出 `[]{Mean, Weight float64}` 自行编码 | `AsBytes` / `ToBytes` / `FromBytes`：均值存为 **float32 增量**（有精度损失），计数为 uvarint【源码 [serialization.go](https://github.com/caio/go-tdigest/blob/9f4547b08ddf621ffc3f07141d6923ebf54dbd5d/serialization.go#L26-L60)】；【实测】c=100 时 7,614 B |
| 并发 | 无同步 | 无同步 |
| 许可 | Apache-2.0 | MIT |
| 维护 | 唯一 tag v0.0.1；master 最后一次提交 2021-02-16；未归档 | 最新 tag v5.0.0，最近提交 2025-11-29，过去 12 个月 0 个提交；README 自述 “actively maintained” |
| 依赖 | 无运行时依赖 | `gonum`、`leesper/go_rng` |

## 3. 其他压测工具实际用的是什么

| 工具 | 实际做法 | 证据 |
|---|---|---|
| **wrk2** | HdrHistogram 的 C 版（代码内嵌 `hdr_histogram.c`）。`hdr_init(1, MAX_LATENCY, 3, ...)`，量程 24 小时（微秒），3 位有效数字；每线程两个直方图（修正协调遗漏的 / 未修正的），汇总时 `hdr_add` 合并 | 【源码 [src/wrk.c](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/src/wrk.c#L10)】【文档 [README](https://github.com/giltene/wrk2/blob/44a94c17d8e6a0bac8559b53da76848e430cb7a7/README.md)】 |
| **vegeta** | t-digest：`github.com/influxdata/tdigest v0.0.1`，compression=100，放在一个 `estimator` 接口后面。另外精确保存 total / min / max。vegeta 的分布式用法是把各机的原始结果流合并后再统计，不合并 digest | 【源码 [lib/metrics.go](https://github.com/tsenart/vegeta/blob/a5dcbf48acd83383d3687c3634ce067a54b06983/lib/metrics.go#L160-L200)、go.mod】 |
| **k6**（本地） | 内置 `TrendSink` **保存全部原始样本**（`values []float64`），取分位数时排序 + 线性插值——精确但内存随样本数线性增长。（`NewTrendSink` 的注释仍写 “with the OpenHistogram circllhist histogram”，但实现不是） | 【源码 [metrics/sink.go](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/metrics/sink.go#L107-L160)】 |
| **k6**（上报 Grafana Cloud） | 自研的 HDR 风格直方图 `internal/ds/histogram.Hdr`：2 的幂分大桶、每个大桶内 2^7 等分，`map[uint32]uint32` 稀疏存储，最小分辨率 0.001，另存精确 min / max / sum / count；不是 `hdrhistogram-go` | 【源码 [internal/ds/histogram/hdr.go](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/internal/ds/histogram/hdr.go)】 |
| **k6**（Prometheus remote-write 输出） | 可选把 Trend 映射为 Prometheus 原生直方图（`trendAsNativeHistogram`） | 【源码 [remotewrite/config.go](https://github.com/grafana/k6/blob/e6d70bbfca75e2a7cb776466ce2242e3260c9f08/internal/output/prometheusrw/remotewrite/config.go#L76-L80)】 |
| **Gatling**（开源版报告） | t-digest 的 Java 实现：`org.elasticsearch:elasticsearch-tdigest 8.15.5`，`new MergingDigest(100.0)` | 【源码 [GeneralStatsBuffers.scala](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/gatling-charts/src/main/scala/io/gatling/charts/stats/buffers/GeneralStatsBuffers.scala#L58-L60)、[Dependencies.scala](https://github.com/gatling/gatling/blob/9fdf7b47f223145a71bfde233dbb8904cc4193e7/project/Dependencies.scala#L54)】 |
| **Locust** | 自研：`dict[int, int]`（毫秒 → 次数），key 取约 2 位有效数字（<100 取整，<1000 取到 10，<10000 取到 100，其余取到 1000），注释说明目的是 “limits the dict to ~310 unique keys, which is important for bandwidth in distributed mode”。worker 上报用 `get_stripped_report()`：序列化后立即 `reset()`，即**记完即清的差量上报**；master 逐 key 相加合并；另有 `diff_response_time_dicts` 用两份快照相减得到最近 N 秒的分布 | 【源码 [locust/stats.py](https://github.com/locustio/locust/blob/95cad0ba06979bcaacdcfd595d3bcc7c0567b601/locust/stats.py#L124-L190)】 |

观察：五个工具里，两个用 HdrHistogram 或其变体（wrk2、k6 云端路径），两个用 t-digest（vegeta、Gatling），一个自研相对误差分桶（Locust，结构上与 ultron v2 最接近，但按有效数字而非固定步长取整）。没有一个用 DDSketch 的官方库；k6 把 Prometheus 原生直方图当作输出格式而非进程内的统计结构。需要在节点间合并分布的两个（Locust、k6 云端）都选了固定边界的桶结构。

## 4. 对比表

实测列的条件见 §6（100 万样本，单 goroutine）。“1% 档”“0.1% 档”指把各库调到大致相当的相对精度。

| 维度 | HdrHistogram（`hdrhistogram-go`） | DDSketch（`sketches-go`） | Prometheus 原生直方图（`client_golang`） | t-digest（`influxdata` / `caio`） |
|---|---|---|---|---|
| 精度保证形式 | 相对误差（N 位有效数字，N=1..5） | 相对误差（任意 α，对分位数值有形式化保证） | 相对误差（桶宽因子 2^(2^-n)，n=-4..8；无显式 α 保证） | 秩精度，尾部更高；对值无上界 |
| 值类型 / 量程 | `int64`，构造时固定量程，越界报错 | `float64`，无需声明量程 | `float64`，无需声明量程 | `float64`，无需声明量程 |
| 内存 | 稠密：固定，3 位 ≈188 KB、2 位 ≈27 KB（1μs–1h）；Packed：随非空桶增长 | 随非空桶增长；1% ≈4 KB、0.1% ≈43 KB【实测】；可设桶数上限（折叠一端） | 随非空桶增长；schema 5 ≈62 KB、schema 8 ≈413 KB【实测】；可设桶数上限 | 由 compression 定；c=100 ≈21–27 KB，c=1000 ≈200 KB【实测】 |
| 记录一次【实测】 | 稠密 ≈6 ns；Packed ≈99 ns | ≈11–22 ns（视映射 / 存储） | ≈94–109 ns | influx ≈115–130 ns；caio ≈413 ns |
| 自带并发安全 | 否 | 否 | 是（无锁原子操作） | 否 |
| 合并 | 同参数无损；越界计数丢弃并报告数量 | 同映射无损（非折叠存储）；映射不同则报错 | 同 schema 无损，跨 schema 降到低分辨率；但 `client_golang` 无合并 API | 近似、非确定性桶加；`influxdata` 的 `Merge` 未进 tag |
| 序列化 | HDR V2（zlib+base64，跨语言）；或 `Export()` 自行编码 | 自定义紧凑二进制（可零分配）或 protobuf（跨语言） | protobuf（Prometheus 生态） | `caio`：自定义二进制（均值 float32 有损）；`influxdata`：无 |
| 序列化大小【实测】 | 3 位 15,952 B；2 位 3,352 B | 1%：1,346 B（二进制）/ 8,024 B（pb）；0.1%：9,012 B / 62,749 B | schema 3：410 B；schema 5：1,305 B；schema 8：8,329 B | `caio` c=100：7,614 B；c=1000：56,346 B |
| 取差量 | 无 `Subtract`（Java 版有）；可 `Reset()` 记完即清，或导出计数自行相减 | 无减法；可 `Clear()` 记完即清 | 埋点端只有累计值；减法在 `prometheus/prometheus` 的 `FloatHistogram.Sub` | 算法上不能相减；只能记完即清 |
| 进程内取分位数 | 有 | 有 | **无**（在 Prometheus 服务端） | 有 |
| 精确 min/max/sum | 无（近似），需另存 | 有可选封装 `DDSketchWithExactSummaryStatistics` | sum / count 精确；无 min / max | `influxdata` 内部记 min/max 但未导出；需另存 |
| 协调遗漏修正 | 自带 `RecordCorrectedValue` | 无 | 无 | 无 |
| 运行时依赖 | 无 | `google.golang.org/protobuf` | `client_golang` 及其依赖（ultron 已依赖旧版） | `influxdata`：无；`caio`：`gonum`、`go_rng` |
| 许可证 | MIT | Apache-2.0 | Apache-2.0 | Apache-2.0 / MIT |
| 维护（截至 2026-12-19） | v1.4.0；近 12 个月 34 提交 | v1.4.8；近 12 个月 7 提交 | v1.25.0；非常活跃；选项注释仍标 experimental | `influxdata`：2021 年后无提交；`caio`：v5.0.0（2025-11），之后无提交 |
| 压测工具采用 | wrk2（C 版）；k6 云端路径用自研近似结构 | 未见 | k6 作为输出格式 | vegeta（`influxdata`）、Gatling（Java 版） |

## 5. 与 ultron v3 前提相关的取舍点（只列事实）

对照地图里的设计规模“单节点 20 万 TPS 以上、集群 50 节点”：

1. **记录路径的开销与并发模型绑定。** 20 万 TPS 即每 5μs 一次记录。HDR 稠密版、DDSketch 的记录在 10–20 ns 量级但都不带同步，实际热路径成本取决于外层是互斥锁、分片还是每 goroutine 一份再合并；Prometheus 的 100 ns 已含并发安全。v2 现状是“互斥锁 + map 写”。
2. **内存与统计维度数相乘。** HDR 稠密版每个直方图固定 27–188 KB；按“每事务名 ×（可能的）每时间片”展开后与数量成正比。DDSketch、Prometheus、HDR Packed 按非空桶计费，但 Packed 的记录慢一个数量级（README 建议热路径用稠密版、存档用 Packed）。
3. **量程要不要预先声明。** HDR 需要固定上限，超限样本被拒绝（返回 error），调用方必须决定怎么处理；其余三者不需要。
4. **增量上报只有两种做法**，各候选都没有现成的“累计快照相减”API：
   - 记完即清（区间直方图）：四者都能做（`Reset` / `Clear` / 新建），与 Locust 的 `get_stripped_report` 同构；主控端只做加法。
   - 累计快照相减：只对固定边界的桶结构在数学上成立（HDR、DDSketch、Prometheus），但都要自己写或引入 `prometheus/prometheus`；t-digest 不可能。
5. **合并是否确定。** 桶结构（HDR / DDSketch / Prometheus）的合并是逐桶整数或浮点相加，结果与合并顺序无关、可重放；t-digest 的合并结果依赖顺序（`caio` 还依赖随机数）。
6. **序列化大小与编码成本。** 一次上报的体积：Prometheus pb 与 DDSketch 自定义二进制最小（1% 档约 1.3 KB），HDR V2 因固定走 zlib+base64 较大且有压缩 CPU 成本（可用 `Export()` 绕开，自行编码）。
7. **精度档位的可选粒度。** HDR 只有 1%（2 位）/ 0.1%（3 位）这样的十倍档；Prometheus 是 2 倍档（4.3% / 2.2% / 1.1% / 0.54% / 0.27% / 0.14%）；DDSketch 任意。
8. **进程内出报告。** 一次性运行模式要在进程内按阈值判定，需要本地算分位数；`client_golang` 不提供。
9. **输出到 Prometheus。** 若进程内结构是 2 的幂次根分桶（Prometheus schema），可直接用 `prometheus.NewConstNativeHistogram` 暴露；其他结构暴露为原生直方图需要重新分桶（有损），或继续像 v2 那样暴露预计算的分位数。DDSketch 的 `ChangeMapping` 提供了通用的重新分桶工具。

## 6. 实测方法与原始结果

- 环境：Linux amd64，12th Gen Intel Core i7-12650H，Go 1.26.11。
- 版本：`hdrhistogram-go v1.4.0`、`sketches-go v1.4.8`、`client_golang v1.25.0`、`caio/go-tdigest/v5 v5.0.0`、`influxdata/tdigest` master（`fc98d27`）。
- 数据：2^20 个样本，单位微秒，对数正态（中位 20ms，σ=1），其中 0.1% 替换为 1–30s 的均匀分布离群值，最小钳到 1μs；固定随机种子。
- 记录开销：`go test -bench`，单 goroutine，2000 万次迭代，循环复用上述样本；所有候选均为 0 allocs/op。
- 内存：记录前后 `runtime.ReadMemStats` 的 `HeapAlloc` 差（粗略，小对象上有噪声；HDR 用 `ByteSize()`）。
- 误差：与排序后的精确分位数比较。

```
记录（ns/op）
hdr-dense-3sig                      5.86
hdr-dense-2sig                      5.52
hdr-packed-3sig                    99.4
ddsketch-default-log-1pct          22.4
ddsketch-cubic-dense-1pct          10.8
ddsketch-log-collapsing2048-1pct   21.4
prom-native-factor1.1              94.3
prom-native-factor1.02            109.1
tdigest-caio-c100                 412.6
tdigest-influx-c100               130.0
tdigest-influx-c1000              114.8

相对误差（p50 / p90 / p99 / p99.9 / p99.99）
hdr-dense-2sig            0.219% 0.187% 0.269% 0.045% 0.418%
hdr-dense-3sig            0.060% 0.011% 0.028% 0.386% 0.002%
ddsketch-default-1pct     0.426% 0.194% 0.405% 0.322% 0.890%
ddsketch-default-0.1pct   0.097% 0.074% 0.069% 0.418% 0.066%
tdigest-caio-c100         0.007% 0.004% 0.025% 0.210% 0.094%
tdigest-caio-c1000        0.001% 0.001% 0.001% 0.191% 0.042%
tdigest-influx-c100       0.017% 0.005% 0.838% 356.7% 2.869%
tdigest-influx-c1000      0.006% 0.001% 0.068% 14.51% 0.328%
```

说明：p99.9 一列在这份数据上正好落在分布断层处（正常样本与离群样本之间），精确分位数本身对秩极其敏感，所以 HDR 3 位、DDSketch 0.1% 在这一列也超出了标称精度——这是“分位数取哪个秩”的定义差异被断层放大，而非桶量化误差。t-digest 的大误差同样源于此，但量级不同。这一列只应读作“断层处各结构的表现差异”，不代表一般情况。Prometheus 原生直方图因 `client_golang` 无分位数函数，未测误差。

对照：同一数据喂给 v2 的 `findResponseBucket` 产生 474 个 map key。

## 7. 未能从一手来源核实的内容

- DDSketch、t-digest 的论文只读了 arXiv 摘要页，正文里的内存上界证明、基准数字未逐条核对；文中关于它们的定量数字都来自库源码或本文实测。
- HdrHistogram 的“N 位有效数字”对应的确切最坏相对误差未找到一手文档给出的公式；文中只引用了 README 与 JavaDoc 的原话和例子。
- Prometheus 各 schema 的最大相对误差是按桶宽因子推导的，规范没有以这种形式给出。
- Gatling 只查了开源版（`gatling-charts`）；Gatling Enterprise 的实现不公开，未查。
- 维护活跃度只看了提交数、tag 和归档状态，没有评估 issue 响应或 bus factor。
- 实测只有一台机器、一种分布、单 goroutine，未测并发争用、未测编码 / 解码 / 合并的耗时。
- 未深入的其他候选：`openhistogram/circonusllhist`（Apache-2.0，README 自述为 “fixed log-linear histogram”，最近提交 2025-01；其精度档位未核实）、OpenTelemetry Go SDK 的 exponential histogram、`VictoriaMetrics/metrics` 的直方图。
