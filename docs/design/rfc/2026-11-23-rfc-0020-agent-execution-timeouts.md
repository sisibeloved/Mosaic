# RFC-0020 Agent 分阶段动态超时与群聊后台回传

| 状态 | 创建日期 | 适用范围 | 核对的代码版本 |
|---|---|---|---|
| 首版 1–4 已实现并通过独立审校（2026-11-26）；§6 为后续提案 | 2026-11-23 | 群聊发言、房间独立任务、Mission Run 的 CLI/Harness 执行 | 设计核对 `b27908b37cbd`；首版 R3 补丁 `89fc9a652f02` |

**设计决定**：Runtime 在执行开始时确定整轮硬截止时间。每次模型调用、每个工具调用分别按自身可观测的活动续期。阶段静默触发核查，可信进展允许调整预计完成时间，硬预算耗尽即请求停止。Room 单独决定为顺序发言等多久。以上判断由本地 Runtime 和 Room 按事件执行，各 Agent 继续平等参与讨论，无需 Conductor。

本提案扩展 [RFC-0002 Harness 端口](2026-08-25-rfc-0002-agent-protocol.md)、[RFC-0012 群聊交互](2026-09-01-rfc-0012-chat-model.md) 和 [RFC-0018 Runtime 与 Mission](2026-10-28-rfc-0018-personal-agent-swarm.md)。首版及后续范围见 §7。

## 1. 现状与预算归属

| 入口或组件 | 当前行为 | 首版设计 |
|---|---|---|
| 群聊 | Codex、Kimi、MiniMax、ZCode、Claude 的生产装配均传入 180 秒，适配器自行创建任务超时。五者的生成提示词另写有“约 2 分钟”。 | Room 标明意图评估、发言生成等用途，Runtime 选择相应策略。提示词如需提示收尾，引用本轮实际预算。 |
| 房间独立任务 | `run_timeout_seconds` 默认 600 秒，执行开始时读取设置。内层 CLI 仍可能在第 180 秒结束。 | 该设置作为本轮硬预算；适配器接收剩余时间。调整设置作用于后续任务。 |
| Mission Run | Run 进入 running 时按契约快照的 `max_wall_clock_seconds` 落库，空值表示契约未设墙钟。提交给 Supervisor 的 `Task.Deadline` 却另填“现在加 30 分钟”。 | 有契约期限时直接传递该绝对时间；无契约期限时采用显式的 Runtime 默认硬预算，记录策略来源，保留契约字段的空值含义。 |
| Kimi 事件 | 原生与 WSL 执行器均在 `cmd.Wait()` 后返回缓冲输出，再解析 `stream-json`。`Handle.Updates()` 返回已关闭的草稿通道。 | 运行期间读取结构化事件，并按实际 CLI 版本验证可见阶段。执行结果仍经 `Result()` 返回。 |

入口必须传任务用途。群聊发言、房间独立任务和 Mission 都可能使用 `KindGenerate`，仅凭它无法选对预算。对可持久恢复的执行，保存实际硬截止时间及其来源，供重启恢复和结果提交共同核对。房间的 `floor.granted.expires_at` 当前有单独的 30 秒提示值；发言许可、工作区租约和执行超时各自约束不同的操作。[生产装配与 Mission 提交](../../../internal/app/app.go) · [房间任务](../../../internal/room/runs.go) · [发言许可与发布](../../../internal/room/engine.go) · [Kimi 适配器](../../../internal/agent/adapter/kimi/kimi.go) · [Mission 墙钟强制](../adr/ADR-0036-dispatch-update-slot-addressing-wallclock.md)

## 2. 三种时间约束

| 约束 | 如何确定或调整 | 到期动作 |
|---|---|---|
| 阶段等待窗口 | 每次进入阶段时取该阶段的策略；只有属于当前调用的有效活动才滑动窗口。 | 标记“疑似停滞”，核查原作业或进入一次有限宽限。 |
| 软目标时间 | 按任务用途给出初始预计完成时间。工具完成、检查点更新等可信进展可在剩余硬预算内修订预计时间，记录依据。 | 标记延迟。Harness 支持对原任务发送控制信号时，可请求收尾。Room 可让出顺序发言位置（§5）。 |
| 整轮硬上限 | 启动时取任务允许的绝对期限与上游有效期限中较早者，记录来源。同一轮内的工具调用、格式矫正、历史查询重提共享剩余预算。 | 停止派发新的受管工具，向执行器和可取消的在途操作发出取消，进入停止确认流程（§4）。 |

在 Go 中，由 Runtime 管理本次执行的预算，Supervisor 将同一 Context 和绝对截止时间传给适配器。Mission 以进入 running 的时刻起算；后续启动会话、排队或重提都不能重新获得一整份预算。后台可续跑的发言由任务生命周期持有 Context，Room 结束前台等待仅解除等待者。RPC 建连时限和工具独立上限可更短，但要能报告具体超时环节。Go 的子 Context 受父期限约束，已经发出的 RPC 或 CLI 也不会随应用层软目标的更新而自动改期。[Go context.WithDeadline](https://pkg.go.dev/context#WithDeadline)

```go
// 结构示意。hardDeadline 已由本次执行的入口解析。
hardCtx, stop := context.WithDeadline(parentCtx, hardDeadline)
defer stop()
runCtx, cancelRun := context.WithCancelCause(hardCtx)
defer cancelRun(nil)

// Adapter 使用 runCtx。Watchdog 只更新自己的阶段计时器；
// 同一次停滞的宽限耗尽时调用 cancelRun(ErrStalled)。
```

## 3. 运行事件与滑动期限

### 3.1 谁的事件可以续期

适配器在本地接收事件时关联 `run_id`、`attempt_id`、事件类型、序号、模型调用 ID 或 `tool_call_id`，并记录本地接收时间。Mission 可用已有 Run ID 与 attempt 次数表达这对身份；房间执行由宿主关联任务与尝试。序号用于去重，只有当前尝试、当前调用的事件才参与判断。本地间隔使用单调时钟；外部服务时间仅供诊断。

| 信号 | 示例 | 对时间的影响 |
|---|---|---|
| 心跳 | SSE ping、CLI 进程仍在、原作业查询连续返回同一 running 状态 | 仅更新存活记录。 |
| 活动 | 新的模型输出增量、工具产生可区分的新输出 | 刷新所属阶段的静默窗口。空增量、重复日志、重放事件、同一请求的重试提示不刷新。 |
| 进展 | 工具返回结果、已处理数量增加、检查点版本前进、产物已生成 | 刷新或结束所属阶段，可据此调整软目标。每项进展只计一次。 |

| 阶段 | 观察对象 | 窗口规则 |
|---|---|---|
| 等待模型响应 | 当前模型调用的首个有效内容或明确执行事件 | 从调用开始计时，按模型及推理模式等待。收到首段内容转入流式阶段；若首个事件是工具调用，直接转入工具阶段。 |
| 模型流式生成 | 当前调用的有效增量 | 从最近一次有效增量起算。进入工具阶段即停止沿用模型流式窗口。 |
| 工具执行中 | 指定 `tool_call_id` 的原作业 | 有可信进度时观察事件间隔；只有开始和结束时按该类工具的完整耗时等待，例如允许编译安静运行。已知独立硬时限照常生效。 |
| 工具结束后等待模型 | 后续模型调用 | 上次调用的首响应窗口已消费。从新调用开始重新等待首个事件。并发工具分别计时、分别结束，一个工具的输出不能替另一个续期。 |

执行事件走独立于公开草稿的内部通道。Watchdog 消费元数据，界面订阅脱敏的阶段、等待时长与状态。逐行读取应覆盖 native 和 WSL；协议输出与诊断分开处理，慢界面不得阻塞读取和监督。流关闭、解析出错、进程退出、结果通过校验是不同事实。解析出错或提前 EOF 要标记观测降级，仍在硬期限内等候权威结果或执行错误。

若某个 CLI 只暴露最终响应，运行期间无法可靠区分远端长推理和卡死。对此采用保守的等待预算；没有可信静默阈值时仅提示延迟，由硬上限回收。Kimi 优先接入实时读取，以实际版本的事件样本决定启用哪些阶段；本地心跳不能补出远端进度。[Harness 端口](../../../internal/agent/port.go) · [RFC-0012 附录 H 的观测基线](2026-09-01-rfc-0012-chat-model.md)

### 3.2 何时检查

`D_check = min(D_hard, t_event + W_phase)`。其中 `t_event` 取当前阶段最近一次有效事件的接收时间，尚无事件时取阶段开始时间。计时器醒来时复核阶段、调用和最新事件；一次唤醒本身不能更新 `t_event`。若多个调用在途，下一次唤醒取各自检查时刻中的最早值。软目标和房间等待可以另行唤醒，均不改写该公式。

以下时间均从任务开始起算，仅演示机制。硬上限 600 秒、软目标 180 秒、模型首响应窗口 150 秒、流式静默窗口 40 秒、该工具窗口 180 秒。

| 时刻 | 事件 | 下一步 |
|---|---|---|
| 0 秒 | 发起模型调用 | 首响应检查定在 150 秒。 |
| 90 秒 | 收到首段有效内容 | 切换到流式窗口，下次检查在 130 秒。 |
| 110 秒 | 启动工具 | 转为等待该工具，检查改到 290 秒。 |
| 180 秒 | 到达软目标 | 标记延迟；工具仍在允许窗口内，继续执行。 |
| 250 秒 | 工具完成，并发起第二次模型调用 | 新调用的首响应检查定在 400 秒。 |
| 280 秒 | 第二次模型调用开始输出 | 静默检查改到 320 秒。 |
| 300 秒 | 结果通过校验并确认完成 | 正常结束。若此处没有完成事件且 280 秒起持续静默，则 320 秒进入疑似停滞。 |

## 4. 疑似停滞、取消确认与结果归属

```mermaid
flowchart TD
    A["执行中"] -->|"阶段静默到期"| B["疑似停滞"]
    B -->|"收到匹配的有效事件"| A
    B -->|"一次宽限耗尽"| C["请求取消"]
    A -->|"硬期限或用户取消"| C
    B -->|"硬期限或用户取消"| C
    A -->|"权威结果通过校验"| D["完成"]
    B -->|"权威结果通过校验"| D
    C -->|"确认执行已停止"| E["已终止"]
    C -->|"停止确认窗口耗尽"| F["取消未确认"]
    F -->|"后续收到停止回执"| E
```

每次连续静默仅给一次宽限，结束时刻取静默检查时刻加宽限与硬截止时间的较早者。优先查询持相同作业 ID 的原任务，或检查受管子进程；仅收到心跳或重复 running 状态不会重开宽限。提供方没有查询能力时等待这一次宽限即可。另起模型调用询问“还在吗”无法核验原请求。硬期限和已生效的用户停止意图直接触发停止，提交时再仲裁与完成同时到达的情形。

“疑似停滞”和“取消未确认”是执行监督状态。界面分别显示停止原因和停止确认情况。Go 的取消函数发出信号后即可返回；远端 RPC 的服务端逻辑也需要协作停止。适配器需区分已确认的本地进程退出与仍未知的外部作业结果。[Go CancelFunc](https://pkg.go.dev/context#CancelFunc) · [gRPC Cancellation](https://grpc.io/docs/guides/cancellation/)

- **已请求停止**：按本次尝试记录用户取消、阶段停滞或硬期限耗尽等原因，拒绝新的工具派发和发布。即使取消确认窗口超时，原尝试也不能恢复发布权。
- **迟到结果**：提交时复核 run/attempt、持久停止事实、期限及现行发布围栏，按现有事务或 CAS 规则只收一次。旧尝试的结果仅作审计。对于 Mission，保持已有 `canceled` 业务终态与墙钟原因 `wall_clock_exceeded`；执行器是否已退出单独记录，仍可能写工作区时沿用租约保护。[Mission 停止协议](../adr/ADR-0029-mission-pause-resume-cancel.md) · [Run 停止与迟到审计实现](../../../internal/run/run.go)
- **外部副作用与重启**：执行结果未知时先查原作业回执，必要时按原幂等键核对。无法证实时保留未知并进入现有处置流程，阻止调度器直接重跑可能已执行的动作。宽限、连接恢复或应用重启都不创建新的尝试。[Run 崩溃恢复](../adr/ADR-0030-run-crash-recovery.md)

## 5. 群聊让出发言位置，后台任务继续

Room 管理前台发言等待期限，Runtime 管理执行期限。前台等待从该座位获得发言位置时开始，可参考初始软目标；后续任务预计完成时间推迟，不应让其他座位被迫追加等待。

1. **让位**。A 超过发言等待期限，Room 记录原消息、线程、执行尝试和待补充状态，显示“A 仍在执行，完成后补充”，随即允许 B 发言。A 继续持有同一个运行句柄和剩余预算；Room 不重新发起任务。座位状态通过界面投影呈现，避免提示自身触发新一波讨论。
2. **回传**。A 完成时，用同一尝试申请一次新的补充发布机会，通过现行房间、身份、暂停与发布校验后，以 `reply_to` 引用原消息、沿用原线程。原顺序 grant 已消费，让位与正常完成竞态只允许一种发布路径胜出，补充正文至多一份。其他座位期间发出的普通消息不会隐式取消 A。
3. **停止或替代**。用户明确取消、暂停使原授权失效，或明确操作用新任务替代 A 时，记录停止或替代事实，迟到结果只进审计。同一 Agent/session 仍占用时沿用其并发限制，其他座位可以照常推进。应用重启后若无法核实后台执行结果，显示“结果未知”，避免重复派发。

## 6. 用历史耗时调整阶段窗口（后续）

首版记录阶段数据，使用配置窗口。样本足够时，对阶段 s 采用下式，其中 X 是该阶段实际观测量，ε 是候选误判水平，margin 用于覆盖抖动，窗口下限和上限由策略配置。分位数选择参考下游延迟与可接受误超时比例。[AWS Builders’ Library](https://aws.amazon.com/builders-library/timeouts-retries-and-backoff-with-jitter/)

$$
W_s = \operatorname{clamp}\!\left(Q_{1-\epsilon_s}(X_s) + m_s,\; W_{\min,s},\; W_{\max,s}\right)
$$

这里的 $m_s$ 是阶段 $s$ 的余量。

| 观测对象 | 该桶的一条样本 |
|---|---|
| 等待模型 | 每次调用开始至首个有效响应的耗时，包括工具返回后的下一次调用。 |
| 流式模型 | 同一模型调用内，相邻有效增量的间隔。 |
| 仅有起止事件的工具 | 一次工具调用的完整耗时。 |
| 有可信进度的工具 | 同一工具调用内，相邻进度事件的间隔。 |

初期按适配器、模型、阶段分桶，工具再按类别区分；积累后才细分推理档位、输入规模。小样本桶回退到配置值。记录超时截断的位置与原因，例如第 180 秒被取消意味着实际耗时至少 180 秒。估计时按右删失样本处理；尾部分位数无法可靠估计时继续使用配置值。上线前按完整任务轨迹回放，再仅记录候选策略会做出的决定，与最终结果对照。验收看整轮误取消率、停滞发现耗时、超时原因及无法核实的比例；单个事件间隔的 P99 无法代表整轮误取消率。

Temporal 的单次执行、含重试的整体时限和心跳超时提供了分层参考。未来引入远程 Worker 时，可在心跳通道使用 φ-accrual 估计链路异常程度；任务是否推进继续由阶段事件判定。[Temporal Activity timeouts](https://docs.temporal.io/encyclopedia/detecting-activity-failures) · [Akka Phi Accrual Failure Detector](https://doc.akka.io/libraries/akka-core/current/typed/failure-detector.html)

## 7. 交付顺序与验收

| 顺序 | 交付内容 | 可复现的验收场景 |
|---|---|---|
| 首版 1 | 统一群聊、房间独立任务和 Mission 的预算与取消传递，提示词使用实际预算。 | 600 秒房间任务能跨过 180 秒；60 秒 Mission 到 60 秒触发墙钟停止。矫正重试复用剩余预算，更早的父期限优先。 |
| 首版 2 | Harness 增加执行期间的事件通道，优先验证 Kimi 的 native/WSL 读取及各版本可见事件。 | 用逐行写入后保持运行的子进程，证明首个可识别事件在退出前到达。提前关流后以失败退出，界面应显示执行失败；仅有终态的 CLI 按降级策略运行。 |
| 首版 3 | 加入阶段滑动窗口、有限宽限和取消确认，记录阶段样本。 | 用可控时钟复现 §3 的 300 秒成功和 320 秒疑似停滞两条路径。宽限内有效活动可恢复；仅重复心跳则取消。持续输出不能越过 600 秒。模拟停止回执丢失和旧尝试晚到，确认未知可见且不会重跑或发布。 |
| 首版 4 | 发言等待与后台运行解耦，回传可追溯且幂等。 | A 让位后 B 先发言，A 最终引用原消息且只发布一次。让位与完成同时发生、让位后收到普通消息、显式取消或暂停后恢复、后台期间重启，逐项核对 §5 的结果。 |
| 后续 | 小样本回退、含删失样本的分位数估计与整轮回放；有远程 Worker 后再评估心跳异常检测。 | 长尾样本被截断时窗口不会因只看成功样本而缩短。候选窗口按完整任务实测误取消率评估后再启用。 |

### 首版开发与独立审校（2026-11-24）

负责人已授权开发上表首版 1–4。需求管理者跟踪候选版本、测试与问题关闭情况。Kimi Code 使用 `kimi-code/k3.1-pro` 并显式选择思考强度 `max` 开发。正式审校由使用相同模型、相同强度的独立子 Agent 完成，另开会话依据 RFC、候选差异和测试证据审阅。

每轮审校记录候选提交或补丁标识、发现级别、影响路径、复现条件和验证结果。出现 P0 或 P1 时，由开发者修复并产出新候选；审校者在新候选上复核原问题与相关回归，同时检查修复引入的问题。该轮仍有 P0/P1 即继续循环。只有最终候选通过 §7 首版验收，且审校记录中未关闭的 P0、P1 均为零，才可标记完成。

| 检查点 | 已有证据 | 状态 |
|---|---|---|
| 开发前基线 | `fbd2daa4a117`。核心包与五家适配器通过 `go test -race -count=1 ./internal/agent/... ./internal/room ./internal/run`。 | 已核对 |
| 开发候选 | 开发会话 `session_5ff0f80d-a2f0-4877-a221-f4513fc72b19` 通过 ACP 显式选定并回读 `kimi-code/k3.1-pro`、`thinking=max`。原开发者完成两轮修复并交付 R3。 | 首版四项已验收 |
| 正式审校与复审 | 独立会话 `session_41c49517-b44a-4249-ba8c-3d6e907b0205` 回读同型号与 `max`。候选标识覆盖相对基线的实现和验收测试，含新增文件；交付记录与设计索引单独保存。 | R3 通过，未关闭 P0 = 0、P1 = 0 |

11 月 25 日诊断（北京时间）。macOS 系统代理由 FlClashCore 在 `127.0.0.1:7890` 监听；Work 子进程使用会话注入的本地代理。同批无凭据探测经同一个 Work 代理，访问 `chatgpt.com` 得到 CONNECT 200 和 HTTPS 200，访问 `api.kimi.com/coding/v1/models`、`auth.kimi.com` 均已连上代理，但在 CONNECT 超时，TLS 尚未开始。这两个域名均在当前会话允许列表之外。独立写入对照中，项目目录可创建、删除临时文件，`~/.kimi-code/sessions/` 与 `~/.kimi-code/credentials/` 均返回 `EPERM`；此前 CLI 刷新 OAuth 时的临时写入也报同一错误。个人 Codex 配置为 `on-request`，当前 Work 执行策略仍禁止发起沙箱外审批。

使用本机原有 Kimi 配置，从当前 Work 直接调用 `kimi -m kimi-code/k3.1-pro` 发送最小请求，CLI 以退出码 1 报 `storage write failed: permission denied`，没有模型回执。本机 Mosaic 项目的 Kimi 历史在 11 月 23 日 22:39 有已完成记录，包含 `kimi-code/k3.1-pro` 和用量事件。11 月 25 日 22:04 桌面端内嵌服务及模型列表检查成功。两项分别验证了历史模型调用和当天桌面端启动。

11 月 25 日在完全访问权限的 Codex 会话复测。Kimi 的 `sessions` 与 `credentials` 目录均通过临时文件创建与删除测试。无凭据访问 Kimi API 的模型列表收到 HTTP 401，访问认证域名根路径收到 HTTP 404，两者的 HTTPS CONNECT 都返回 200。Kimi Code 2.7.2 的最小模型请求返回 `provider managed:kimi-code has no credential configured`，本地访问令牌与刷新令牌均为空。CLI 已启动官方设备授权。基线 `fbd2daa4a117` 上重新运行 `go test -race -count=1 ./internal/agent/... ./internal/room ./internal/run` 通过。

设备登录成功后，原模型请求返回 `READY`，基线全库 `go test -race -count=1 ./...` 通过。使用 2.7.2 的 `-p --output-format stream-json` 执行含三秒等待和固定输出的工具调用。进程退出前，stdout 已出现 `assistant.tool_calls[]` 和匹配的 `role=tool`、`tool_call_id`。本次采样中，两行均在第 19.59 秒到达，工具已返回固定输出。该样本支持识别已完成工具，无法据此设置“工具运行中”的实时静默阈值。

首项开发增量的独立实测：600 秒房间任务经 Room、Supervisor、native Kimi 执行器运行延迟 182 秒的桩 CLI，182.97 秒时观测到一份公开结果。60 秒 Mission 的执行器收到了契约绝对期限；以真实时钟运行，60.001 秒后进入 `canceled`，原因 `wall_clock_exceeded`。另测冷启动耗尽预算的边界，30 毫秒任务遇到 120 毫秒的可取消 Boot 时，初始增量仍将任务交给 Session.Run。最终候选须验证 Boot 可见期限、过期不派发。

阶段监督接线后的中间回归：同一 182 秒安静子进程在第 170.09 秒被误停。150 秒首响应窗口与 20 秒宽限套在了缺乏实时阶段证据的 CLI 上。需求管理者补入 `TestBudgetExpiresDuringSessionBoot`、`TestFinalOnlyObservationSurvivesPhaseSilence`、`TestCaptured272ToolResultCountsAsProgress` 和 `TestObserveClosedStdoutBeforeProcessExit` 四条回归，另在最终候选重跑 182 秒场景。Kimi 2.7.2 的脱敏工具转录与哈希已纳入适配器 fixtures。

11 月 26 日，R1 送审前再次运行同一长任务，用时 182.31 秒并恰好发布一次。独立检查通过冷启动过期、提前 EOF、已完成工具的识别、迟到成功不得发布，以及 native 与模拟 WSL 命令边界的进程退出前读行。开发者报告全库单测、核心包 race、vet、前端生产构建与三条生成链验证通过。

R1 独立验证通过 `go test -race -count=1 -tags it ./...`、`go test -race -count=1 -tags st ./...` 及 Windows amd64 服务端交叉编译。显式设置 `MOSAIC_ST_KIMI` 调用已登录的真实 Kimi CLI：服务端测试房间在 24.93 秒内完成评估、生成和公开发言。另在隔离的 Chrome 中挂载实际任务与座位状态组件，核对运行中、让位、结果未知和取消未确认文案；为活动任务输入理由并确认后，组件恰好提交一次正确的 run ID 与理由。

#### R1 独立审校（11 月 26 日）

候选补丁 SHA-256 为 `5bb3181a2cfc8cf2b9bcba142bec1832cefe87068a9915b729ceaa0dead49921`。

| 级别 | 路径与触发条件 | 核验结果 |
|---|---|---|
| P1-1 | Kimi 2.7.2 的工具起止转录同批送达，工具完成后模型继续安静运行。 | 已独立复现。监督器启用了下一次首响应静默窗口，在硬期限前误报停止。 |
| P1-2 | Mission 未设契约期限，Runtime 默认期限已过。 | 已独立复现。扫描仍留下运行中的 Mission；内存和 SQLite 的终态判断也只看契约字段。 |
| P1-3 | Supervisor 返回取消未确认，底层执行器继续运行。 | Run 将包装器返回当作执行器退出，可能提前释放工作区 lease。 |
| P1-4 | 补发正文的首次 CAS 遇到并发取消、身份变化或普通新波。 | 已独立复现取消落库后仍发布一份正文。普通新波的 epoch 变化会错误撤销补发。 |
| P1-5 | 结果在硬期限前返回，Room 正文等待写入或 CAS 重试时已过期。 | 前台发言、独立任务和后台回传在实际提交时缺少统一的期限复核。 |
| P2-1 | 停止未确认后底层执行器迟到返回结果。 | 包装器保留固定返回值，Room 可能只有瞬态通知，缺少可持久查询的迟到审计。 |

#### R2 修复与复审（11 月 26 日）

候选补丁 SHA-256 为 `0eba6189408e489cbdb39f523ddac8dee3ee06528f816a5c04dcc8cff73cea93`。开发者回归覆盖下列生产边界。

| R1 项目 | R2 验证入口 |
|---|---|
| P1-1 | `TestKimiTranscriptSilenceDoesNotTriggerPhaseCancel`、`TestWatchdogToolGraceIsIndependentPerCall`、`TestWatchdogRejectsStaleCallStageAndToolEvents`。 |
| P1-2 | `TestRuntimeDefaultDeadlineArbitratesSuccessAndError`、`TestRuntimeDefaultWallClockStoreIT` 检查 Run 和 SQLite 的扫描与终态，空契约字段保留原义。 |
| P1-3 | `TestCancelUnconfirmedPersistsUnknownAndHoldsLease`、`TestExpiredLeaseDoesNotAuthorizeRetryOfUnconfirmedMission`、`TestParentCancellationStartsStopConfirmation` 及五家适配器的 WSL 取消用例。 |
| P1-4 | `TestDeferredPublishWindowRechecksCancellation`、`TestDeferredPublishWindowAuthorizationMatrix` 复现补发 CAS 与取消、普通新波、暂停恢复和换座的交错。 |
| P1-5 | `TestRunResultCannotCommitAfterWaitingPastHardDeadline`、`TestForegroundPublishRechecksHardDeadline`、`TestROPPublishRechecksHardDeadline`、`TestDeferredROPPublishRechecksHardDeadline` 和 `TestRejectedPublishHasNoDocOrSheetSideEffects`。 |
| P2-1 | `TestIndependentRunCancelUnconfirmedLateSuccessPersisted`、`TestDeferredCancelUnconfirmedLateSuccessPersisted`、`TestDeferredROPCancelUnconfirmedLateSuccessPersisted`、`TestCancelUnconfirmedActualLateResultAuditedAndReleasesLease` 和 `TestStalledRunCannotPublishAfterStopConfirmationExpires`。 |

R2 经独立验证通过全库带 race 的单元、集成及系统测试、Windows amd64 交叉编译和在线 Kimi 系统测试。真实计时用例中，182.38 秒时房间恰好发布一份正文；60.10 秒时 Mission 按 `wall_clock_exceeded` 停止。

R2 独立复审关闭 P1-1、P1-2、P1-5 和 P2-1；首版 1、2 通过（WSL 为模拟启动器口径）。首版 3、4 各有一条 P1 未关闭，均已独立复现并退回原开发者：

- **P1-3**：Kimi WSL 启动器退出、guest 无回执时，Mission 装配把“未确认”包装为“已停止”。另在 `stopGrace` 后才收到“未确认”时，Run 后台路径将其记为已确认并释放一次 lease。
- **P1-4**：补发正文已经进入存储追加、尚未写入时，并发移除座位完成。内存座位变化没有推进房间版本，旧座位仍发布了一份正文。引擎关停同样需要与实际提交有确定的先后顺序。

#### R3 修复与复审（11 月 26 日）

候选补丁 SHA-256 为 `89fc9a652f027f1a20a26d62db0655843c179b188c852a0ed9666a31e2990111`。原开发者将未确认回执的分类贯通 Kimi、Supervisor、Mission 和 Run 的同步、后台收尾。Room 将座位变更、引擎关停与实际正文追加按同一锁序执行。需求管理者在此候选重复运行 R2 的反例：跨层传递未知和宽限后未知各三次通过，无版本冲突的撤位与补发并发五次通过。

独立审校者核对两项修复并亲自运行 app、Run 和 Room 三组目标测试，全部通过。审校指出，独立任务的正文已进入存储提交时，关停可能等待正在进行的写入；生产 SQLite 配置的单次忙等待为 5 秒。管理者使用可阻塞的存储桩验证，关停在 300 毫秒仍等待，放行后即可返回。审校将其列为非阻塞限制。其余独立验证通过全库 `-race` 单元、集成和系统测试、Windows amd64 交叉编译、真实 Kimi 发言及 Chrome 组件操作。最终计时复测为房间 182.31 秒后恰发一条、Mission 60.003 秒后因墙钟停止。

**正式结论（11 月 26 日 05:41，北京时间）：R3 通过。** 同一独立审校会话书面确认，R2 遗留的 P1-3、P1-4 均已关闭，§7 首版四项全部通过，未关闭 P0、P1 均为零。五家 CLI 的生产装配分别通过仓库 CI 提供的桩系统测试；真实 Kimi CLI 在测试房间完成了发言。WSL 验证覆盖模拟启动器、实际适配器读流和生产调用链，Windows/WSL 实机仍待验证。
