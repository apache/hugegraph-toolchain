# HTTP quick / standard 吞吐入口 v0.2

状态：首版实现已完成，本机与 Linux Docker 的协议联验、真实 HG 默认 quick 及短窗口 standard 功能链已验证。固定交付包的默认 standard 已在三个 HG HTTP 栈上完整运行，每组 132 个测量单元；本轮使用私有 tmpfs、8 GiB 驱动及显式 90 分钟预算。该记录仍为描述性观察，性能资格须通过[阶段一验收](phase1-acceptance.md)的相应门；默认时限见[整任务预算](http-total-deadline.md)。两档均使用固定并发闭环：请求完成后立即补发，
主指标是测量窗内正确完成的请求数/秒。旧 `http preset` v0.1 保留原定义。
Go 控制器组织 HTTP 任务、校准与独立复测，重读原始证据并生成 SVG 报告。请求由 profile 选择的 Go 或 Node 执行器发送，目标服务须已部署。

新生成的 profile 使用 `0.1.0-draft.2`。多行题显式使用整数范围，ASCII 大响应由 1 KiB 块拼成单个字符串。
11 题的原参数、返回形状、顺序和答案摘要不变。旧 profile 继续绑定 [draft.1](../benchmarks/http-serving-v0.1-draft.1/spec.md)。
对比服务器版本时，从同一版题集为两个目标分别生成 profile 并重测。脚本执行时间也计入耗时。

默认 HTTP 题集只发送与图无关的脚本，不带 `aliases.g`。部分旧版网关会在执行脚本前校验遍历源。
遇到 `Aliases map should be provided` 时，在 `http generate` 的 settings 文件中加上以下字段，再生成新 profile。

```json
{ "traversalSource": "__g_DEFAULT-hugegraph" }
```

替换为服务端已注册的 `__g_<图空间>-<图名>`，名称由字母、数字和下划线组成，整个遍历源最长 128 字符。
需要鉴权的服务还应设置 `authorizationEnv`，值为保存完整 Authorization 请求头的环境变量名。先用 `http generate --dry-run` 核对
`benchmark.traversalSource` 和每题的 `body.aliases.g`，再按原流程注册 Go 执行器。不要直接编辑已生成的 profile。
预检、测量、后检及本地校准使用相同的别名。工具不会猜测图名或在失败后切换请求重试。
题目脚本和答案不变，带别名的请求单独绑定校准缓存和报告。跨版本比较应使用同一遍历源，带别名与不带别名的结果分开展示。

报告展示正确吞吐和延迟的变化。[评分规则](../benchmarks/http-serving-v0.1/scoring-policy.json)尚未启用自动回归判定。
正式判定前需要在目标环境用同版本重复实验估计噪声，再用已知退化验证灵敏度，并在版本对比开始前固定阈值。

## 使用

已有服务及生成的 HTTP Serving profile 时：

```sh
hgbench http throughput describe
hgbench http throughput run go-profile.json --preset quick --out ./quick-001 --dry-run
hgbench http throughput run go-profile.json --preset quick --out ./quick-001
hgbench http throughput run go-profile.json --preset standard --out ./standard-001
```

profile 沿用现有 `http generate` / `http engine register` 入口，保存目标、编码、执行器和独立答案。
新版调度覆盖该 profile 的旧负载、时间与重复设置，具体覆盖值在 dry-run 和新 `plan.json` 中展示。
quick 选择三道代表题，standard 覆盖全部 11 题；题目脚本与答案保持不变。
较低可压缩响应的补充题属于后续题集版本，本增量尚未加入。

| 参数                       | quick                                 | standard                       |
| -------------------------- | ------------------------------------- | ------------------------------ |
| 题目                       | scalar-add / rows-4096 / string-1024k | 原 11 题                       |
| 并发探索                   | 1 / 4 / 16                            | 1 / 2 / 4 / 8 / 16 / 32        |
| 每探索点预热 / 测量        | 2s / 8s                               | 5s / 10s                       |
| 复测点                     | 每题候选点                            | 峰值候选及一个对照档，最多两点 |
| 每复测点预热 / 测量 / 轮数 | 5s / 30s / 1                          | 5s / 30s / 3                   |
| 固定窗口上限               | 195s，3分15秒                         | 3300s，55分钟                  |

这张表仅适用于 HTTP 线，与图查询默认时间分别定义。固定窗口不含首次校准的 80s，
任务准备、服务前后检查、排空、分析及收尾另计。时长为配置推导，实际耗时看 run 状态。
默认复用现有服务，复测使用新时间窗与新 driver 进程；没有自动重启或独立 JVM 复现声明。

`--settings overrides.json` 可覆盖 `describe` 中的设置。自定义窗口明确记录为
`customSettings=true`；联验时使用短窗口不能当作完成默认标准档测量。
并发必须严格递增；流程不在预算不足时自行减少题目、轮数或窗口。

## 运行环境与错误定位

Go 在发请求前检查现有进程快照。Linux 缺少 `/proc/self/ns/time` 时，普通运行保留进程内单调时钟区间，
报告标注 `go-time-namespace-unavailable` 和 `processClockVerified=false`。主机身份关联仍要求完整标识。
其他必要标识缺失或已记录的标识格式错误时，按字段和系统路径定位。离线分析读取原始证据，无需在分析机上重建相同命名空间。

Node 在首个请求前验证已有运行时元数据。遇到 `DIRECT_CLOCK_INTEGER_PRECISION`，可按 `field`、`type` 和 `source` 区分文件属性、进程标识和时钟值。
前台 `http run` 如果在核验原始证据时失败，查看 `summary.stage`、`summary.diagnostic` 以及 `summary.stderr`。
原始记录封存完成只说明采集结束，报告核验仍可能失败。

### 单题测后检查失败

HTTP 和图查询的测后检查会再执行当前题。若测前检查通过、计划内的测量记录已全部核对，只有测后检查失败，且还有下一题，控制器会向同一 Gremlin 入口发送一次 `1 + 1`。该请求沿用认证和遍历源，最多 2 秒，受原请求超时与剩余预算限制，不重试、不计分。只有收到正确结果 2 才继续下一题。通过此检查仅表示服务能处理轻量请求。

失败题保留记录，不产生确认值。整组仍为 `partial`，可在 `state.json` 和报告 JSON 的 `stages[].recoveryCheck` 查看额外检查结果。测前失败、校准失败、取消或证据不完整时仍停止。离线重建不访问服务。

## 校准与复用

首次执行启动已有固定正确响应 provider，使用两个代表检查：

- scalar-add：1000 rps，64 个在途上限，10s 预热 + 30s 测量。
- rows-4096：40 rps，64 个在途上限，10s 预热 + 30s 测量。

provider 使用预先构造且经独立参考验证的响应，校准期间不调用 HG。
保留 provider 计数/资源、driver 原始请求与完整答案校验；启动前的首个资源样本单独保留，
不用于稳态 provider 余量判断。校准仅覆盖所记录的 loopback 路径、结构、大小和请求率。
大字符串、不同网络路径、超出速率及后续图查询语义校验都不能自动继承资格。

已注册的 Go 执行器使用 Go 响应服务和 `light-go-driver-v1` 身份。旧版 Node 执行器保留 `light-http-driver-v1`。两者独立记录运行时负载，切换执行器或变更校准身份会重新校准。

缓存默认位于 `<root>/calibration/`，可用 `--cache` 指定。缓存绑定执行器、源码、主机资源、
编码、连接/超时、完整校验方式和题集摘要。复用时重新读取并独立验证 raw 与 provider 摘要。
`passed` 与 `limited` 的完整诊断记录均可复用，复用后保留原状态和限制；
部分执行、损坏原件或不匹配记录不会被复用。这样相同环境的已知问题不会导致每次自动重跑。

需要新的记录时显式运行：

```sh
hgbench http throughput calibrate go-profile.json --out ./calibration-002 --refresh-calibration
```

缓存引用原始证据目录，不能只保留缓存 JSON 后删除原件。跨目录迁移时应一起保存原件，
路径失效后将作为 cache miss，旧记录不会被改判。

## 选点与质量边界

HTTP 和图查询自 `0.2.1` 起按测量窗口内的正确吞吐选峰值候选。相同吞吐优先无风险档，再选较低并发。
quick 只复测候选。standard 优先加测达到探索峰值 95% 的最低其他合格档，否则选更高的最近合格档，没有更高档时选较低的最近合格档。
不增加测量窗口。重建 `0.2.0` 报告时仍按旧规则还原当时的候选和复测档位。

探索可保留以下风险，原始问题仍在报告中。预热中的驱动压力、漏发及可确认的 HTTP 429/503 单独记录。
测量期只有全部失败都能归因于 HTTP 429/503 且合计不超过已发送请求的 2%，才允许带着拒绝记录进入复测。
Go 驱动的累计 CPU 节流不超过测量窗口的 1%，且配额、内存、调度证据能排除其他压力时，也可进入复测。
错答、超时、测量漏发、预算耗尽、无法归因的失败仍排除。上述例外仅用于选点，不适用于校准或确认。

报告按同一并发档全部合格的复测窗口取中位数。最高中位数对应 `peakConcurrency`。
达到该峰值 95% 的最低已确认并发为 `recommendedConcurrency`，对应吞吐为 `recommendedGoodput`。
`plateauGain` 默认 0.05，用于选择对照档和计算推荐门槛，不改变峰值选择。
只有一档合格时，两者相同。未确认时保留空值。资源隔离未证明仍为 unknown，结果仅供描述性观察。
若所有选中档位都未达到要求，运行与离线报告都将该题标为复测未完成，保留已有观测并继续下一题。
P99 样本不足时继续显示 unknown。报告不提供跨题总分、业务 SLO 容量或统计显著性保证。

HTTP 和图查询的逐轮表按并发档标注「已确认」「有条件参考」或「不可用」，列出正确吞吐、P99 及预热和测量各自的 CPU 限流微秒数。所有轮次齐全、答案正确且唯一问题为轻微限流时，可作为参考。限流累计时间须不超过对应窗口的 1%，CPU 不超过声明配额的 80%，内存未超限且无调度迟到。参考档保留原始问题，不计入峰值、推荐并发或完成判定。JSON 见各题的 `calibrationCoverage[].pointHealth.retestStatus`。

排空及在途数来自客户端请求记录。请求超时、取消后，目标是否仍在执行查询须由目标侧证明；
客户端在途数归零不能证明目标空闲，也不能据此排除对后续窗口的影响。预热中的请求错误同样使该点失去候选资格。

当前便利入口尚未自动关联目标 JVM / GC 与宿主 swap 的逐窗证据，报告明确显示环境 unknown，
`performanceAccepted=false`。正式性能使用仍须关闭 HG 内存监控触发的手动 GC（或记录获准高阈值）、
验证 swap 关闭，并补齐目标与测量窗口关联。现有受控环境/比较工具继续可用。
请求和答案校验成功属于工具功能验收，不能据此宣布数据库容量或完整阶段一验收完成。

### 发送速率与 HTTP 503

正确吞吐按窗口内完成且通过答案检查的请求计算。发送速率计入已发出的所有请求，闭环下快速失败也会提高这个数字。
报告把测量期的 HTTP 503 次数除以同期已发送数，排除预热、未发和其他状态码。零发送时拒绝率留空。
出现 503 时标注过载信号，具体原因需结合服务端日志确认。延迟分位数只取正确响应。
逐次表和 `runs.csv` 同时保留发送速率、503 百分比和 HTTP 状态分布。

## 预算、取消和恢复

`--budget-ms` 默认覆盖本次运行，`--budget-mode total` 为默认值；`stage-sum` 要求覆盖预览中的
保守阶段预留。未自定义 settings 的 HTTP standard 默认总上限为 5,400,000 ms（90 分钟）；
固定预热/测量窗口仍为 55 分钟。显式 `--budget-ms` 优先，quick、图测试和校准专用模式沿用各自推导。
自定义 settings 沿用窗口推导预算，dry-run 展示 `fixedWindowMs`、`defaultBudgetMs`、实际 `budgetMs`。
请求执行、校准、准备和 reader 共享剩余时间，不自动续跑。
到时记录 partial / 未完成项，保留清理时间；若报告未能在剩余预算内完成，写入 `reportFailure`，
之后可离线重建。硬上限依赖操作系统正常终止和文件系统响应，超时回执不等于清理证明。

默认每阶段最多 100 万请求、每个 child 最多 1GiB trace、整次最多 8GiB trace，磁盘剩余
低于 2GiB 时停止。均可在 settings 中配置。命中上限不参与饱和判断，原计数与预算理由保留。
旧 profile 的请求数和 trace 取值没有自动更改。

入口为前台编排，SIGINT / SIGTERM 会取消同一个 active child 并收尾。
`state.json` 保存 task ID、已完成阶段与未完成题目；原始 child 使用现有 task 生命周期。
若 CLI 被强杀或 SSH 断开，先检查原状态及原 task，必要时取消该 task；不删除原目录重试。
provider 在控制进程消失后收到 EOF 即退出，另有时间上限。首版不支持整流程 detach 或自动恢复。

```sh
hgbench --root ./state task status --id task-...
hgbench --root ./state task cancel --id task-...
hgbench http throughput report ./standard-001 --out ./standard-rebuilt
```

离线报告逐份重验测量 raw，并复核阶段配置、选点与复测身份。原目录可迁移后重建，无需修改冻结计划。校准栏展示运行/缓存复用时核验的记录，不代表离线报告重新授予校准资格。缺失或损坏数据保留为 partial。
复用现有 HTML / JSON / CSV 和逐项 SVG；新增并发—正确吞吐曲线，曲线及每个指标图可独立导出。

2026-10-28 反馈修正：Go 失败包装的根错误和未完成运行身份保留在 partial 中，嵌套 result 不进入有效统计。
确认值显示实际窗口数；默认三轮共享同一服务 JVM，独立 JVM 重复、平衡候选顺序和 A/A 资格需外部实验。
校准 provider 的新 summary 保留最多 16 种错误来源/code/次数/首末单调时刻，计数单位为错误处理器事件，
不能直接当作失败请求数。旧错误计数与 limited 判定保持；请求原文、认证头和 rawPacket 不写入诊断。

离线 `http throughput report` 可选 `--target-diagnostics /observations/manifest.json`，
将已有 GC 日志及 swap 采样按近似墙钟关联到固定阶段窗口，并归档原始附件；
用法、内容锁及限制与[图查询的离线诊断](graph-query.md#可选的已有-gc--swap-日志诊断)共用。
它不启动采集、不排除慢点，也不补授正式逐窗环境资格。
