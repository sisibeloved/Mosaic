// 房间引擎（RFC-0012 群聊交互模型）：消息流驱动，任何 message.posted（人类或
// agent）触发去抖反应窗口（默认 3s，窗内新消息重锚合并）→ 到期开一个反应波：
// round.opened（内部记账——快照 Timeline 不收录）→ 全员意图评估（观察→判断，
// silent=自决不回）→ 意愿放行（无中央选人；记分卡分仅作波内排序与 band 透明）
// → sequential 发授/生成/发布（CAS 迟到围栏；逐发言人生成时刷新语境——后发者
// 可见同波先发消息与波中人类插话）→ 每条发布再开新窗口 → round.closed。
// 终止（v1.43 裁定：对话环检测整体退役——双边辩论是目标场景，无病理实录不设闸）：
// 意愿静默是唯一结构闸（全员 silent → quiescent，不再开窗）；人类暂停随时掐断。
// 崩溃语义：反应窗口为内存 timer——崩溃即静默，不重复开波（人类补发即续）。
package room

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attention"
	"github.com/sisibeloved/Mosaic/internal/contextx"
	"github.com/sisibeloved/Mosaic/internal/outbox"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

// AgentSeat 房间内一个 agent 参与者（Profile 决定适配器，ParticipantID 为房间内身份）。
type AgentSeat struct {
	ParticipantID string
	Profile       agent.Profile
}

// ReceiptStore 上下文回执落库端口（nil 则跳过落库，M1 测试场景）。
type ReceiptStore interface {
	InsertReceipt(ctx context.Context, receipt contextx.Receipt) error
}

// ReceiptLister 回执流水查询端口（v1.70 展示对齐：正式面可查"模型实际看到了
// 什么"；nil 则 httpapi 回执端点 404——测试装配）。
type ReceiptLister interface {
	ReceiptsOf(ctx context.Context, roomID string, limit int) ([]contextx.Receipt, error)
}

// DraftSink 草稿流出口（安全子集：text_delta/stage；广播侧负责可见性，M1 仅 public）。
type DraftSink func(roomID, participantID string, update agent.DraftUpdate)

// WaveSkipSink 波门控跳过通知出口（reason：paused | thread_inactive | no_seats）。
// 瞬态信号——门控跳过不是语义事件，不落事件日志；广播侧以瞬态帧投递，
// 供开发者模式在房间内向用户解释"为什么没人说话"。
type WaveSkipSink func(roomID, reason string)

// SeatStatusSink 座位级状态通知出口（M4-2 协作状态）。status ∈
// eval_failed | generate_failed；detail 携适配器错误串（配额/网络/超时的
// 真实原因——v1.50/58 实证此类原因此前只进日志，房间内零感知）。瞬态：
// 失败不是事件族成员，权威重建面是 intent.recorded（沉默）/message.posted
// （发言）——失败态断线不补发，面板如实标注时点。
type SeatStatusSink func(roomID, participantID, status, detail string)

// EngineConfig 引擎依赖。
type EngineConfig struct {
	Store          AtomicStore
	Reader         EventReader // 历史读取（floor share / epoch / 预算账本重建）
	Agents         *agent.Supervisor
	Seats          []AgentSeat
	Budget         contextx.Limits // 预算上限（0 = 不限；防失控而非精确计费）
	ReactionWindow time.Duration   // 反应窗口去抖时长（RFC-0012 §2.1；0 = 默认 3s）
	// ProactiveSilence 主动开口静默期（OQ-A/M3-3，MaiBot 式）：波链静默（quiescent
	// 收波）后该时长无人类消息，则主动开一波（agent 自决是否起话）。0 = 关闭。
	ProactiveSilence time.Duration
	Receipts         ReceiptStore // 可选
	OnDraft          DraftSink    // 可选：草稿流出口
	OnWaveSkip       WaveSkipSink // 可选：波门控跳过通知（开发者模式可观测性）
	// OnSeatStatus 可选：座位级失败通知（M4-2 协作状态）——评估/生成失败时
	// 携原因发瞬态帧（SSE seat.status；不入事件日志——失败不是事件族成员，
	// 重建面以 intent.recorded/message.posted 权威事件为准）。
	OnSeatStatus SeatStatusSink
	Logger       *slog.Logger // 可选，缺省 slog.Default()（波中止/门控不再静默）
	Claims       ClaimStore   // 可选：durable handoff（二轮审校 #9；nil = 无声明直驱，测试场景）
	// AttachExcerpt 可选：附件语境摘录渲染器（RFC-0013）——nil = 不注入附件
	// 内容（纯测试装配）；生产由 app 注入（读数据目录 + RedactSecrets）。
	AttachExcerpt func(contextx.AttachmentInfo) string
	// AgentAttachments 可选：Agent 工作区产物的受管附件导入口；nil = 正文保留并标记附件不可用。
	AgentAttachments AgentAttachmentStore
	// Docs 可选：doc_ops 代写面（RFC-0014 §2.7）——nil = 无文档面（doc_ops
	// 到达一律降级为空 refs；纯测试装配）。生产注入 *doc.Service。
	Docs DocProxy
	// Sheets 可选：sheet_ops 代写面（RFC-0017 §4.3，doc_ops 同纪律）——nil =
	// 无表格面（sheet_ops 降级空 refs）。生产注入同一 *doc.Service。
	Sheets SheetProxy
	// DocExcerpt 可选：文档语境摘录渲染器（§2.7 读面①）——nil = 不注入文档
	// 摘录；生产由 app 注入（doc.GetDoc + RenderExcerpt 8k runes + RedactSecrets）。
	DocExcerpt func(docID string) string
	// RunTimeout 独立任务执行时长上限（M4-1；0 = 缺省 10min——长于单轮 180s）。
	RunTimeout time.Duration
	// RunTimeoutFunc 可选的活读面（OQ-B 设置族首员，M4-1 切片 B）：非 nil 且
	// 返回正值时优先于 RunTimeout——设置页变更无须重建引擎即时生效（每次
	// executeRun 拉起时读取，在途 run 不受影响——代次语义与取消一致）。
	RunTimeoutFunc func() time.Duration
	// SpeechWait 顺序发言前台等待；超时后同一尝试转后台补充发布。
	SpeechWait time.Duration
	// SpeakGateFunc 发言资格闸活读面（RFC-0012 附录 K，设置族 speak_gate_*）：
	// nil = 缺省束（闸开，阈值 0.30 / 冷却 0.20）。变更无须重启，对下一波生效。
	SpeakGateFunc func() SpeakGateSettings
	// ReplyOrPassEnabled 可选的 ROP 门（M4-3，设置族第二员 reply_or_pass_mode）：
	// 缺省 nil = 启用；false = 资格座位回退两阶段（A/B 控制组，指标仍入账）。
	ReplyOrPassEnabled func() bool
	// OnPathMetric 可选的路径指标出口（M4-3 A/B 测量面）：ROP/两阶段的
	// 场景、路径、结果与耗时（装配层落 JSONL）。
	OnPathMetric func(roomID, seat, scenario, path, outcome string, ms int64)
	Clock        func() string    // occurred_at（RFC3339）
	Now          func() time.Time // 过期时刻计算
	NewID        func(prefix string) string
	Tenant       string
	RoomID       string // 非空 = 只处理该房间；空 = 全部房间（M1 默认）
}

// speakGate 发言资格闸活读（附录 K）：未注入 = 缺省束。
func (e *Engine) speakGate() SpeakGateSettings {
	if e.cfg.SpeakGateFunc != nil {
		return e.cfg.SpeakGateFunc()
	}
	return DefaultSpeakGate()
}

// chatGrantPolicy 群聊模型的引擎内固定策略（RFC-0012：无房间策略面——
// 单条消息长度上限与发授期限为引擎常量，预算为引擎配置）。
type chatGrantPolicy struct {
	GrantExpiry time.Duration // floor.granted 过期期限（生成 fence 提示）
	SpeechWait  time.Duration
}

func defaultChatPolicy() chatGrantPolicy {
	// v1.38（负责人裁定）：token 成本只做统计，不入主线门控——单条上限随截断一并退役。
	return chatGrantPolicy{GrantExpiry: 30 * time.Second, SpeechWait: 180 * time.Second}
}

// 对话环检测已整体退役（v1.43 负责人裁定：双边辩论是目标场景——无病理实录
// 不设闸；终止=意愿静默唯一结构闸 + 人类暂停。历史：v1.29 计数闸 ≥6 → v1.42
// 形制导 → 本版全拆，RFC-0012 附录 F）。

// 评估近窗（dogfood 性能治理）：评估只判"回不回/怎么回"，无需生成的全量语境；
// 收小窗口直接降每次评估的输入 token——单座评估延迟的最大构成。
const evalRecentWindow = 4

// Engine 消费消息流并驱动反应波。
type Engine struct {
	cfg EngineConfig
	// lifecycle 是引擎自有的生命周期 ctx（不随分发器 ctx 结束——分发停止不等于波取消；
	// 但 Close() 会取消它，驱动在途任务取消，进程退出不孤儿化 agent 子进程）。
	lifecycle context.Context
	stop      context.CancelFunc
	// roomQueues 同房间串行队列（反应波执行面）：timer 到期入队，worker 逐波执行，
	// 天然单飞。roomLocks 保留为双保险（endorse 直调路径仍串行）。
	roomQueues sync.Map
	roomLocks  sync.Map
	// reactionTimers per-room 去抖计时器（RFC-0012 §2.1：新消息重置并重锚）。
	reactionTimers sync.Map
	// proactiveTimers per-room 主动开口计时器（M3-3 OQ-A：静默期到点自起一波；
	// 人类消息即取消——人在场就不需要 agent 暖场）。
	proactiveTimers sync.Map
	// seats 动态座位（二轮审校 #1：运行时启用的适配器要能加入当前引擎）。
	// commitMu 线性化座位/生命周期与正文追加；锁序 commitMu → seatsMu → runsMu。
	commitMu sync.RWMutex
	seatsMu  sync.RWMutex
	seats    []AgentSeat
	// runs 任务执行通道（M4-1）：在途 run 的取消句柄（Close/取消命令处置）。
	runsMu   sync.Mutex
	runsRuns map[string]*runState
	// deferred 群聊让位后的原尝试；deferredSeats 防止同座位新波并发重提。
	deferredMu    sync.Mutex
	deferred      map[string]*deferredSpeech
	deferredSeats map[string]string
}

// queueJob 房间串行队列作业：closureEventID 空 = 反应波；非空 = 收束评估
// （M2：与波共用队列天然互斥——收束评估期间不开新波）；memoryReview 非空 =
// 记忆评审（v1.70：波后异步入队，与波/收束同队列串行——评审读清单、写条目
// 与波组装不竞态）。
type queueJob struct {
	roomID         string
	closureEventID string
	proactive      bool
	memoryReview   *reviewRef
}

// reviewRef 记忆评审作业参数（波内最后发布者执行——其 CLI 会话已含本波语境）。
type reviewRef struct {
	roundID  string
	assignee string
}

// roomQueue 单房间串行队列：FIFO channel + 懒启动常驻 worker。
type roomQueue struct {
	ch    chan queueJob
	start sync.Once
}

// NewEngine 构造。ReactionWindow 缺省 3s（RFC-0012 §2.1）。
func NewEngine(cfg EngineConfig) *Engine {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.ReactionWindow <= 0 {
		cfg.ReactionWindow = 3 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{cfg: cfg, lifecycle: ctx, stop: cancel, seats: cfg.Seats}
}

// SetSeats 运行时更新座位（宿主注册表启用状态变化后由装配方调用；快照语义——
// 只影响之后的波，在途波沿用其开始时的座位集）。
func (e *Engine) SetSeats(seats []AgentSeat) {
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	e.seatsMu.Lock()
	defer e.seatsMu.Unlock()
	e.seats = append([]AgentSeat(nil), seats...)
}

func (e *Engine) seatsSnapshot() []AgentSeat {
	e.seatsMu.RLock()
	defer e.seatsMu.RUnlock()
	return append([]AgentSeat(nil), e.seats...)
}

// Close 关停引擎：取消在途波与 agent 任务（适配器经 ctx 击杀子进程组）、
// 停掉全部反应窗口、拒绝新波。已提交事件构成可恢复状态。幂等。
func (e *Engine) Close() {
	e.stop()
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	e.closeRuns() // M4-1：在途任务执行取消（防孤儿子进程）
	e.reactionTimers.Range(func(_, t any) bool {
		t.(*time.Timer).Stop()
		return true
	})
	e.proactiveTimers.Range(func(_, t any) bool {
		t.(*time.Timer).Stop()
		return true
	})
}

// Deliver 实现 outbox.Consumer：人类 message.posted 调度反应窗口（RFC-0012：
// 群聊制——消息是语境而非开会指令）；room.started（resume）重驱动该房间未开波
// 的刺激声明；intent.endorsed 触发人类保送执行面。引擎自产事件不再反馈。
// durable handoff（二轮审校 #9）：配置 ClaimStore 时先落声明行再返回——声明在
// 反应波开波时统一清除（群聊语义：波锚点已覆盖更早刺激——消息是语境不是席位）。
func (e *Engine) Deliver(ctx context.Context, entry outbox.Entry) error {
	var env protocol.Envelope
	if err := json.Unmarshal(entry.Envelope, &env); err != nil {
		return nil // 非信封条目：跳过（毒条目不阻塞分发）
	}
	if e.cfg.RoomID != "" && env.RoomID != e.cfg.RoomID {
		return nil
	}
	switch {
	case env.Type == protocol.EventRunRequested:
		if deferred, _ := env.Metadata["speech_deferred"].(bool); deferred {
			return nil // 让位事件只持久化已运行尝试，绝不作为新任务再次拉起
		}
		// M4-1 任务执行通道：run.requested → 独立执行（与波解耦）。
		var p protocol.RunRequestedPayload
		if json.Unmarshal(env.Payload, &p) == nil && p.RunID != "" {
			e.LaunchRun(env.RoomID, p)
		}
		return nil
	case env.Type == protocol.EventRunCanceled:
		var p protocol.RunCanceledPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			e.CancelRun(p.RunID)
		}
		return nil
	case env.Type == protocol.EventRoomPaused:
		e.cancelDeferredSpeechForRoom(env.RoomID, "room_paused")
		return nil
	case env.Type == protocol.EventRoomStarted:
		if err := e.redriveRoomClaims(env.RoomID); err != nil {
			return fmt.Errorf("engine: redrive room %s claims: %w", env.RoomID, err)
		}
		return nil
	case env.Type == protocol.EventIntentEndorsed:
		e.runEndorse(ctx, env)
		return nil
	case env.Type == protocol.EventClosureProposed:
		// 收束评估（M3-2）：与反应波共用房间串行队列（互斥，评估期间不开新波）
		e.enqueue(queueJob{roomID: env.RoomID, closureEventID: env.EventID})
		e.debug(env.RoomID, "收束评估已入队", "closure_event", env.EventID)
		return nil
	case env.Type != protocol.EventMessagePosted || env.Actor.Kind != "human":
		return nil
	}
	if e.cfg.Claims != nil {
		newly, err := e.cfg.Claims.ClaimStimulus(ctx, env.RoomID, env.EventID, entry.Envelope, entry.GlobalPos)
		if err != nil {
			e.warn(env.RoomID, "stimulus 声明落库失败（退回分发器待重投）", "stimulus", env.EventID, "err", err)
			return fmt.Errorf("engine: claim stimulus %s: %w", env.EventID, err)
		}
		if !newly {
			return nil // 已声明过：outbox 重放/恢复并发的去重
		}
	}
	e.scheduleReaction(env.RoomID)
	e.debug(env.RoomID, "反应窗口已调度", "stimulus", env.EventID)
	return nil
}

// scheduleReaction 去抖反应窗口（RFC-0012 §2.1）：窗口内新消息重置计时并重锚
// （以最新语境开波）；到期把房间号入队，由 worker 串行执行反应波。
func (e *Engine) scheduleReaction(roomID string) {
	if e.lifecycle.Err() != nil {
		return
	}
	if t, ok := e.proactiveTimers.Load(roomID); ok { // 人在场：取消主动开口
		t.(*time.Timer).Stop()
		e.proactiveTimers.Delete(roomID)
	}
	if t, ok := e.reactionTimers.Load(roomID); ok {
		t.(*time.Timer).Stop()
	}
	t := time.AfterFunc(e.cfg.ReactionWindow, func() {
		e.reactionTimers.Delete(roomID)
		e.enqueue(queueJob{roomID: roomID})
	})
	e.reactionTimers.Store(roomID, t)
}

// scheduleProactive 主动开口计时（OQ-A）：静默期到点自起一波（proactive 标记
// 绕开同锚幂等护栏——锚点仍是最新消息，语境不变、自决权在 agent）。
func (e *Engine) scheduleProactive(roomID string) {
	if e.cfg.ProactiveSilence <= 0 || e.lifecycle.Err() != nil {
		return
	}
	if t, ok := e.proactiveTimers.Load(roomID); ok {
		t.(*time.Timer).Stop()
	}
	t := time.AfterFunc(e.cfg.ProactiveSilence, func() {
		e.proactiveTimers.Delete(roomID)
		e.enqueue(queueJob{roomID: roomID, proactive: true})
	})
	e.proactiveTimers.Store(roomID, t)
}

// enqueue 入队并确保该房间 worker 存活（反应波/收束评估共用串行执行面）。
func (e *Engine) enqueue(job queueJob) {
	qAny, _ := e.roomQueues.LoadOrStore(job.roomID, &roomQueue{ch: make(chan queueJob, 256)})
	q := qAny.(*roomQueue)
	q.start.Do(func() { go e.roomWorker(q) })
	select {
	case q.ch <- job:
	case <-e.lifecycle.Done():
	}
}

// roomWorker 单房间常驻消费者：逐作业执行（天然串行；波/收束/记忆评审互斥）。
func (e *Engine) roomWorker(q *roomQueue) {
	for {
		select {
		case <-e.lifecycle.Done():
			return
		case job := <-q.ch:
			if job.memoryReview != nil {
				e.runMemoryReview(e.lifecycle, job.roomID, *job.memoryReview)
				continue
			}
			if job.closureEventID != "" {
				e.runClosure(e.lifecycle, job.roomID, job.closureEventID)
				continue
			}
			e.runReaction(e.lifecycle, job.roomID, job.proactive)
		}
	}
}

// redriveRoomClaims resume 后重驱动该房间未开波的刺激声明（复审 #10）——
// 群聊语义：调度反应窗口即可（波锚定最新语境，声明在开波时清除）。
func (e *Engine) redriveRoomClaims(roomID string) error {
	if e.cfg.Claims == nil {
		return nil
	}
	claims, err := e.cfg.Claims.PendingClaims(e.lifecycle)
	if err != nil {
		e.warn(roomID, "resume 重驱动扫描失败（退回分发器待重投）", "err", err)
		return err
	}
	for _, c := range claims {
		if c.RoomID == roomID {
			e.warn(roomID, "resume 重驱动未开波的刺激声明", "stimulus", c.StimulusEventID)
			e.scheduleReaction(roomID)
			return nil
		}
	}
	return nil
}

// RecoverClaims 启动恢复：扫描声明未清的刺激——重调度反应窗口。
func (e *Engine) RecoverClaims() {
	if e.cfg.Claims == nil {
		return
	}
	claims, err := e.cfg.Claims.PendingClaims(e.lifecycle)
	if err != nil {
		e.warn("", "claim 恢复扫描失败", "err", err)
		return
	}
	rooms := map[string]bool{}
	for _, c := range claims {
		var env protocol.Envelope
		if json.Unmarshal(c.Envelope, &env) != nil {
			_ = e.cfg.Claims.DeleteClaim(e.lifecycle, c.RoomID, c.StimulusEventID) // 信封损坏：清除毒声明
			continue
		}
		rooms[c.RoomID] = true
	}
	for roomID := range rooms {
		e.warn(roomID, "恢复未开波的刺激声明，重调度反应窗口")
		e.scheduleReaction(roomID)
	}
}

// roundOpenedForStimulus 历史中是否存在该刺激的 round.opened（幂等护栏）。
func roundOpenedForStimulus(events []StoredEvent, stimulusEventID string) bool {
	for _, ev := range events {
		if ev.Envelope.Type != protocol.EventRoundOpened {
			continue
		}
		var p protocol.RoundOpenedPayload
		if json.Unmarshal(ev.Envelope.Payload, &p) == nil && p.StimulusEventID == stimulusEventID {
			return true
		}
	}
	return false
}

// roundOpenedSeq 指定轮 round.opened 的 seq（迟到检查的 fence 锚点；0 = 未找到）。
func roundOpenedSeq(events []StoredEvent, roundID string) int64 {
	for _, ev := range events {
		if ev.Envelope.Type != protocol.EventRoundOpened {
			continue
		}
		var p protocol.RoundOpenedPayload
		if json.Unmarshal(ev.Envelope.Payload, &p) == nil && p.RoundID == roundID {
			return ev.Envelope.Seq
		}
	}
	return 0
}

// findEvent 历史内事件定位（endorse 锚点回溯等）。
func findEvent(history []StoredEvent, eventID string) *protocol.Envelope {
	for i := range history {
		if history[i].Envelope.EventID == eventID {
			return &history[i].Envelope
		}
	}
	return nil
}

// lockRoom 取（或建）房间互斥锁。
func (e *Engine) lockRoom(roomID string) *sync.Mutex {
	mu, _ := e.roomLocks.LoadOrStore(roomID, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

func (e *Engine) warn(roomID, msg string, args ...any) {
	e.cfg.Logger.Warn("engine: "+msg, append([]any{"room", roomID}, args...)...)
}

// debug 调试级日志（开发者模式 M1 v1.8）：波链路各环节的 ids 全部落日志——
// 复盘时以任一 id（stimulus/round/grant/task）grep 即可还原完整链路。
func (e *Engine) debug(roomID, msg string, args ...any) {
	e.cfg.Logger.Debug("engine: "+msg, append([]any{"room", roomID}, args...)...)
}

// waveSkip 门控跳过通知（nil 安全；debug 日志之外的房间内可观测面——
// 跳过不落任何事件，没有这条路开发者模式只能看到死寂）。
func (e *Engine) waveSkip(roomID, reason string) {
	if e.cfg.OnWaveSkip != nil {
		e.cfg.OnWaveSkip(roomID, reason)
	}
}

// seatStatus 座位级状态通知（nil 安全；M4-2：失败原因进房间可见面，不再只进日志）。
func (e *Engine) seatStatus(roomID, participantID, status, detail string) {
	if e.cfg.OnSeatStatus != nil {
		e.cfg.OnSeatStatus(roomID, participantID, status, detail)
	}
}

// Seats 当前座位快照（开发者模式状态端点用；与波执行同一份数据）。
func (e *Engine) Seats() []AgentSeat { return e.seatsSnapshot() }

// roomSeats 房间有效座位：全局座位 ∩ 房间 roster（roster 为空 = 全部在席）。
func (e *Engine) roomSeats(history []StoredEvent) []AgentSeat {
	all := e.seatsSnapshot()
	envs := make([]protocol.Envelope, len(history))
	for i := range history {
		envs[i] = history[i].Envelope
	}
	roster := RosterOf(envs)
	if roster == nil {
		return all
	}
	out := make([]AgentSeat, 0, len(all))
	for _, s := range all {
		if roster[s.ParticipantID] {
			out = append(out, s)
		}
	}
	return out
}

// roomHistory 拉全量房间事件（M1 房间规模小；增量缓存随 M2 性能项）。
func (e *Engine) roomHistory(ctx context.Context, roomID string) ([]StoredEvent, error) {
	var all []StoredEvent
	cursor := ""
	for {
		events, next, err := e.cfg.Reader.EventsAfter(ctx, roomID, cursor, 1000)
		if err != nil {
			return nil, err
		}
		all = append(all, events...)
		if next == "" || len(events) == 0 {
			return all, nil
		}
		cursor = next
	}
}

// roomPaused 自事件重建暂停态：最后一个 room.paused 之后无 room.started 即暂停。
func roomPaused(events []StoredEvent) bool {
	paused := false
	for _, ev := range events {
		switch ev.Envelope.Type {
		case protocol.EventRoomPaused:
			paused = true
		case protocol.EventRoomStarted:
			paused = false
		}
	}
	return paused
}

func countRounds(events []StoredEvent) int64 {
	var n int64
	for _, ev := range events {
		if ev.Envelope.Type == protocol.EventRoundOpened {
			n++
		}
	}
	return n
}

// pausedAfter fence（二轮审校 #7；复审 #13）：锚点 seq 之后出现过 room.paused
// （即便其后已 resume）即视为失效——"最终是否暂停"检查挡不住 pause→resume 快速往返。
func pausedAfter(events []StoredEvent, anchorSeq int64) bool {
	for _, ev := range events {
		if ev.Envelope.Type == protocol.EventRoomPaused && ev.Envelope.Seq > anchorSeq {
			return true
		}
	}
	return false
}

// waveTiming 波链路分段耗时（性能定位套件 v1，dogfood 反馈"非常慢"）：事件正文
// 之外的时间维度落 round.closed.metadata.timing——开发者面板波链路视图与波结束
// 日志双面可查；事件溯源的可审计性不受影响（timing 是度量不是语义）。
type waveTiming struct {
	TotalMs     int64            `json:"total_ms"`      // 波全程（入 runReaction → 收波）
	HistoryMs   int64            `json:"history_ms"`    // 历史拉取
	AssembleMs  int64            `json:"assemble_ms"`   // 上下文组装
	EvalMs      map[string]int64 `json:"eval_ms"`       // 逐座意图评估（观察→判断；座位间并行）
	EvalTotalMs int64            `json:"eval_total_ms"` // 评估相墙钟（并行后 ≈ 最慢一座；历史版本为串行求和）
	GenerateMs  map[string]int64 `json:"generate_ms"`   // 逐发言人生成
}

func newWaveTiming() *waveTiming {
	return &waveTiming{EvalMs: map[string]int64{}, GenerateMs: map[string]int64{}}
}

func msSince(start time.Time) int64 {
	return time.Since(start).Milliseconds()
}

// runReaction 一个反应波（RFC-0012 §2.2）：门控 → 开波 → 全员评估（观察→判断）
// → 意愿放行 → sequential 发布 → 收波。锚点 = 最新 message.posted（事件溯源，
// timer 入队时的快照不作数）。
func (e *Engine) runReaction(ctx context.Context, roomID string, proactive bool) {
	if ctx.Err() != nil { // 已 Close：不再开波
		return
	}
	roundID := e.cfg.NewID("rnd")
	timing := newWaveTiming()
	tWave := time.Now()
	// 注意：timing 指针会进 round.closed 事件 metadata（出站盒/SSE 在其它 goroutine
	// marshal 该事件）——收波后不得再写 timing（曾以 defer 补写 TotalMs，race 检测
	// 抓回：落库后的写与异步 marshal 竞态）。中止路径无收波事件，不补账。

	mu := e.lockRoom(roomID)
	mu.Lock()
	defer mu.Unlock()

	tStage := time.Now()
	history, err := e.roomHistory(ctx, roomID)
	timing.HistoryMs = msSince(tStage)
	if err != nil {
		e.warn(roomID, "history 读取失败，波中止", "err", err)
		return
	}

	// 锚点：最新消息（人类或 agent——群聊里任何消息都是观察事件）
	anchor := lastMessage(history)
	if anchor == nil {
		return
	}
	// 幂等护栏：该锚已开过波（timer 竞态/重投）——不双开（主动波豁免：静默自起）
	if !proactive && roundOpenedForStimulus(history, anchor.EventID) {
		return
	}
	// 门控：暂停（人类随时掐断；resume 后经声明重驱动或新消息复活）
	if roomPaused(history) {
		e.debug(roomID, "波跳过：房间暂停", "anchor", anchor.EventID)
		e.waveSkip(roomID, "paused")
		return
	}
	envs := make([]protocol.Envelope, len(history))
	for i := range history {
		envs[i] = history[i].Envelope
	}
	// 门控：线程状态（RFC-0004）——锚点落暂停/关闭/已合并线程不开波
	if anchor.ThreadID != nil && *anchor.ThreadID != "" {
		switch ThreadStateOf(envs, *anchor.ThreadID) {
		case ThreadPaused, ThreadClosed, ThreadMerged:
			e.debug(roomID, "波跳过：线程不在活跃态", "thread", *anchor.ThreadID)
			e.waveSkip(roomID, "thread_inactive")
			return
		}
	}
	// 席位：全员参评（v1.40 负责人裁定：结构冷却拆除——连续发言不再一刀切跳过，
	// 其三道豁免补丁随之消解）。防自言自语交给意图自决静默（agent 评估语境含自己
	// 刚发的最新消息，可自决不回）；互聊链长不设结构上界（v1.43：环检测整体退役，
	// 双边辩论是目标场景）；"互相对答上一条"的滞后由逐发言人生成时语境刷新治本
	// （见第 5 步）。
	seats := e.availableSpeechSeats(roomID, e.roomSeats(history))
	if len(seats) == 0 {
		e.debug(roomID, "波跳过：无 agent 席位", "anchor", anchor.EventID)
		e.waveSkip(roomID, "no_seats")
		return
	}

	policy := defaultChatPolicy()
	if e.cfg.SpeechWait > 0 {
		policy.SpeechWait = e.cfg.SpeechWait
	}
	epoch := countRounds(history) + 1
	e.debug(roomID, "波开始", "round", roundID, "anchor", anchor.EventID, "epoch", epoch,
		"seats", len(seats), "proactive", proactive)

	// 1) round.opened（内部记账：快照 Timeline 不收录；策略面已退役）
	opened := e.newEnv(roomID, protocol.EventRoundOpened,
		protocol.Actor{ParticipantID: "par_system", Kind: "system"}, anchor.EventID, roundID,
		protocol.RoundOpenedPayload{RoundID: roundID, StimulusEventID: anchor.EventID})
	if proactive {
		// 主动波自证：全静默收场的主动波不落任何用户可见消息，波链路视图凭此
		// 标记可辨（否则"主动波从未触发"无从证伪）。
		opened.Metadata["proactive"] = true
	}
	if _, err := e.append(ctx, opened); err != nil {
		e.warn(roomID, "round.opened 落库失败，波中止", "err", err)
		return
	}
	// 声明清账（群聊语义：波锚定最新语境，覆盖更早刺激——消息是语境不是席位）
	e.clearRoomClaims(ctx, roomID)

	// 2) 上下文组装（七层最小 + Receipt）。评估一份小近窗快照（evalRecentWindow，
	// 同时观察语义：全员对同一刺激表态）；生成语境不再开波预组装——逐发言人生成
	// 时刷新（v1.40 裁定：波内盲生成治本），见第 5 步。
	tStage = time.Now()
	seatsMin := make([]contextx.Seat, len(seats))
	for i, s := range seats {
		seatsMin[i] = contextx.Seat{ParticipantID: s.ParticipantID}
	}
	waveBudget := contextx.BudgetState{
		RemainingTokens: remainingTokens(contextx.RebuildBudget(envs), e.cfg.Budget),
		Level:           contextx.RebuildBudget(envs).Level(e.cfg.Budget),
	}
	evalsAsm := e.assembleChat(ctx, contextx.Config{
		RoomID: roomID, TaskID: roundID + ":eval", Mode: "chat", Seats: seatsMin,
		RecentWindow: evalRecentWindow, Budget: waveBudget, AttachExcerpt: e.cfg.AttachExcerpt,
	}, envs, *anchor, false)
	timing.AssembleMs = msSince(tStage)
	evalContext := agent.Context{
		Inline:     evalsAsm.Inline,
		ReceiptRef: evalsAsm.Receipt.ReceiptID,
	}

	// M4-3：单次 reply-or-pass 限定路径（资格座位先行；仅非主动波）。资格判定
	// 纯结构（点名单人/任务交付），命中且能力+设置双门通过 → 一次调用出
	// speak|pass；其余座位照走两阶段。全部座位被 ROP 处理时跳过评估相。
	ropPublished, ropSilent := 0, 0
	if !proactive {
		if elig := ROPEligibility(*anchor, seats, history); len(elig) > 0 {
			seats, ropPublished, ropSilent = e.runReplyOrPass(ctx, roomID, roundID, *anchor, elig, seats, evalContext)
		}
	}

	// 3-4) 全员评估（观察→判断，瘦身上下文）→ intent.recorded 全记录（R-01）→ 意愿清单
	published := 0
	silentCount := ropSilent
	var willing []willingIntent
	if len(seats) > 0 {
		var ok bool
		willing, silentCount, ok = e.evaluateWave(ctx, roomID, roundID, *anchor, history, seats, evalContext, contextx.RebuildBudget(envs), timing)
		if !ok {
			return
		}
		silentCount += ropSilent
	} else if ropPublished > 0 {
		// ROP 发布即新消息 → 开新反应窗口（与两阶段发布同语义）
		e.scheduleReaction(roomID)
	}
	published = ropPublished

	// 5) 意愿放行 + sequential 发布（记分卡分排序，@点名前置；CAS 迟到围栏）。
	// 逐发言人生成时刷新（v1.40 负责人裁定）：每次生成前重读水位重组装——同波
	// 先发者的消息与波中人类插话即时入窗，后发者对最新语境作答（"互相对答上一条"
	// 滞后的治本位）；锚点仍取本波原锚（刺激语义与事件因果链不变）。进程内重组装
	// 微秒级；Receipt 任务号带发言序（:gen0/:gen1…）保证溯源唯一。
	lastPublisher := ""
	for i, w := range willing {
		genHistory, err := e.roomHistory(ctx, roomID)
		if err != nil {
			e.warn(roomID, "生成前历史读取失败，波中止", "err", err)
			return
		}
		genEnvs := make([]protocol.Envelope, len(genHistory))
		for j := range genHistory {
			genEnvs[j] = genHistory[j].Envelope
		}
		genAsm := e.assembleChat(ctx, contextx.Config{
			RoomID: roomID, TaskID: roundID + ":gen" + fmt.Sprintf("%d", i), Mode: "chat",
			Seats: seatsMin, RecentWindow: 10, Budget: waveBudget, AttachExcerpt: e.cfg.AttachExcerpt,
		}, genEnvs, *anchor, proactive)
		genContext := agent.Context{Inline: genAsm.Inline, ReceiptRef: genAsm.Receipt.ReceiptID}
		outcome := e.revealCandidate(ctx, roomID, roundID, *anchor, w.selection(), epoch, w.intentEventID, genContext, policy, timing)
		switch outcome {
		case revealPublished:
			published++
			lastPublisher = w.intent.ParticipantID
			// 每条发布即新消息 → 开新反应窗口（群聊链式语义）
			e.scheduleReaction(roomID)
		case revealRevoked:
			// 迟到/失败：单座撤销（AR-008），波继续
		case revealAbort:
			return // 存储失败中止（已提交事件构成可恢复状态）
		}
	}

	// 6) round.closed（全员 silent → quiescent = 意愿静默终止，不再开窗）
	outcome := "quiescent"
	if published > 0 {
		outcome = "published"
	}
	timing.TotalMs = msSince(tWave)
	closed := e.newEnv(roomID, protocol.EventRoundClosed,
		protocol.Actor{ParticipantID: "par_system", Kind: "system"}, anchor.EventID, roundID,
		protocol.RoundClosedPayload{
			RoundID:       roundID,
			Outcome:       outcome,
			SelectedCount: published,
			SilentCount:   silentCount,
		})
	closed.Metadata = map[string]any{"timing": timing}
	_, _ = e.append(ctx, closed)
	if e.cfg.ProactiveSilence > 0 && len(e.roomSeats(history)) > 0 {
		e.scheduleProactive(roomID) // OQ-A：静默期后 agent 可自起一波
	}
	// v1.70 记忆评审（Hermes 后台评审同构）：有发布的波结束后入队——波内最后
	// 发布者执行（其 CLI 会话已含本波语境）；quiescent 波无可沉淀跳过。
	if outcome == "published" && lastPublisher != "" {
		e.enqueue(queueJob{roomID: roomID, memoryReview: &reviewRef{roundID: roundID, assignee: lastPublisher}})
	}
	e.debug(roomID, "波结束", "round", roundID, "outcome", outcome,
		"published", published, "silent", silentCount,
		"total_ms", timing.TotalMs, "eval_total_ms", timing.EvalTotalMs)
}

// assembleChat 聊天语境组装 + Receipt 落账（评估/生成共用出口）。M3-3 记忆
// 三面在此接线（v1.46 修复 v1.36 失实：胶囊注入此前从未接进引擎——
// capsuleMemoriesOf 是死代码）：恒常平面（编辑后胶囊 + 容量纪律）、按需平面
// （刺激关键词召回近窗外旧消息）、tasklist（pending 承诺，含波龄与 overdue）。
// proactive 波额外注入 OQ-A 标记与承诺指令（适配器据此知道无新刺激、
// 未交付承诺该交付或说明）。
func (e *Engine) assembleChat(ctx context.Context, cfg contextx.Config, envs []protocol.Envelope, anchor protocol.Envelope, proactive bool) contextx.Assembled {
	plane := ConstantPlaneOf(envs) // 恒常平面合并视图：策展条目 + 胶囊（v1.70 单预算）
	cfg.Capsules = capsuleMemoriesProjection(plane.Capsules)
	cfg.Curated = curatedProjection(plane)
	cfg.Tasklist = taskBriefProjection(envs)
	cfg.Retrieved = retrievedProjection(envs, anchor, cfg.RecentWindow)
	// RFC-0014 §2.7 读面①：文档摘录层——渲染器与房间附着集随组装供给
	//（被引用集合由 contextx 自近窗/刺激 refs 解析；附着集取投影序）。
	cfg.DocExcerpt = e.cfg.DocExcerpt
	if e.cfg.DocExcerpt != nil {
		stored := make([]StoredEvent, len(envs))
		for i := range envs {
			stored[i] = StoredEvent{Envelope: envs[i]}
		}
		attached := attachedDocsOf(stored)
		cfg.RoomDocs = make([]string, 0, len(attached))
		for _, d := range attached {
			cfg.RoomDocs = append(cfg.RoomDocs, d.DocID)
		}
	}
	asm := contextx.Assemble(cfg, envs, anchor)
	if proactive {
		asm.Inline["proactive"] = true
		asm.Inline["silence_minutes"] = int(e.cfg.ProactiveSilence.Minutes())
		// OQ-A 承诺指令（v1.44 狗粮实证的治本位：主动波语境此前无"未履行承诺"
		// 概念，宣言后全静默空转）：清单已含 owner，各 agent 对照自查名下任务。
		// v1.53 补执行模型硬事实（mcode 实证：宣言轮零工具调用、后续两轮以
		// "在执行中"为由自选静默——模型误以为有后台执行，任务空转）。
		if len(cfg.Tasklist) > 0 {
			asm.Inline["tasklist_note"] = "本房间有未交付的承诺（见 tasklist，按 owner 认领）：若是你名下的，本轮就该交付——你的会话按轮拉起、没有后台执行，不开口动手任务不会自己推进；'已在执行中'不是静默理由，要么本轮就做（调用工具当场完成），要么说明真实阻塞"
		}
	}
	if e.cfg.Receipts != nil {
		asm.Receipt.CreatedAt = e.cfg.Clock()
		if err := e.cfg.Receipts.InsertReceipt(ctx, asm.Receipt); err != nil {
			e.warn(cfg.RoomID, "context receipt 落库失败", "err", err)
		}
	}
	return asm
}

// capsuleMemoriesProjection 胶囊 → 语境注入投影（恒常平面最小版）。
func capsuleMemoriesProjection(capsules []protocol.ClosureCapsule) []contextx.CapsuleMemory {
	out := make([]contextx.CapsuleMemory, 0, len(capsules))
	for _, c := range capsules {
		mem := contextx.CapsuleMemory{
			ClosureID: c.ClosureID, Type: c.ClosureType, ThreadID: c.ThreadID,
			Conclusions: c.Conclusions, Assumptions: c.Assumptions,
		}
		for _, d := range c.NamedDissent {
			mem.Dissent = append(mem.Dissent, d.ParticipantID+": "+d.Basis)
		}
		out = append(out, mem)
	}
	return out
}

// curatedProjection 策展条目 → 语境注入投影（最新在前——ConstantPlaneOf 已按
// 预算裁剪；此处仅形状投影）。
func curatedProjection(plane CuratedPlaneView) []contextx.CuratedItem {
	out := make([]contextx.CuratedItem, 0, len(plane.Entries))
	for _, e := range plane.Entries {
		out = append(out, contextx.CuratedItem{ID: e.ID, Author: e.Author, Content: e.Content})
	}
	return out
}

// taskBriefProjection pending 任务 → 语境注入投影（申报序；v1.50 带 requester）。
func taskBriefProjection(envs []protocol.Envelope) []contextx.TaskBrief {
	briefs := PendingTaskBriefsOf(envs)
	out := make([]contextx.TaskBrief, len(briefs))
	for i, b := range briefs {
		out[i] = contextx.TaskBrief{
			TaskID: b.TaskID, Owner: b.Owner, Requester: b.Requester, Text: b.Text,
			WavesSince: b.WavesSince, Overdue: b.Overdue,
		}
	}
	return out
}

// retrievedProjection 按需平面：刺激关键词召回近窗外旧消息（top 5；排除
// recent 窗口与刺激本身——重复注入无信息量；event_id 即 provenance）。
func retrievedProjection(envs []protocol.Envelope, anchor protocol.Envelope, recentWindow int) []contextx.RetrievedItem {
	if recentWindow <= 0 {
		recentWindow = 10
	}
	var stimulusBody string
	{
		var p struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(anchor.Payload, &p)
		stimulusBody = p.Body
	}
	keywords := ExtractKeywords(stimulusBody)
	if len(keywords) == 0 {
		return nil
	}
	exclude := map[string]bool{anchor.EventID: true}
	var msgIDs []string
	for i := len(envs) - 1; i >= 0; i-- {
		if envs[i].Type == protocol.EventMessagePosted {
			msgIDs = append(msgIDs, envs[i].EventID)
			if len(msgIDs) >= recentWindow {
				break
			}
		}
	}
	for _, id := range msgIDs {
		exclude[id] = true
	}
	hits := RetrieveRelated(envs, keywords, exclude, 5)
	out := make([]contextx.RetrievedItem, 0, len(hits))
	for _, h := range hits {
		var p struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(h.Payload, &p)
		out = append(out, contextx.RetrievedItem{EventID: h.EventID, Actor: h.Actor.ParticipantID, Body: p.Body})
	}
	return out
}

// clearRoomClaims 波开后的声明清账：本房间全部 pending 声明清除——锚点已覆盖
// 更早刺激（群聊语义）。失败不致命（恢复扫描按已开波清理兜底）。
func (e *Engine) clearRoomClaims(ctx context.Context, roomID string) {
	if e.cfg.Claims == nil {
		return
	}
	claims, err := e.cfg.Claims.PendingClaims(ctx)
	if err != nil {
		return
	}
	for _, c := range claims {
		if c.RoomID == roomID {
			_ = e.cfg.Claims.DeleteClaim(ctx, roomID, c.StimulusEventID)
		}
	}
}

// willingIntent 意愿清单项（评估产物 → 发布顺序）。
type willingIntent struct {
	intent        attention.Intent
	score         float64
	band          string
	intentEventID string
	addressed     bool
	rank          int // 发布顺序（@点名前置，其余记分卡分降序；平局按座位字典序）
}

func (w willingIntent) selection() attention.Selection {
	return attention.Selection{
		IntentID: w.intent.IntentID, ParticipantID: w.intent.ParticipantID,
		Rank: w.rank, Band: w.band,
	}
}

// evaluateWave 全员意图评估（观察→判断）→ intent.recorded 全记录（R-01）→
// 意愿清单（action∈{speak,react} 且预算允许 = 放行；silent = agent 自决不回）。
// 排序：@点名前置，其余按记分卡分降序（band 透明保留，反 Goodhart：不外发精确分）。
func (e *Engine) evaluateWave(ctx context.Context, roomID, roundID string, anchor protocol.Envelope,
	history []StoredEvent, seats []AgentSeat, taskContext agent.Context, baseLedger contextx.Ledger,
	timing *waveTiming,
) (willing []willingIntent, silentCount int, ok bool) {
	weights := attention.DefaultWeights
	histEnvs := envelopesOfStored(history) // M3-4：结构特征输入（推断边/重复风险/多样性）
	// 附录 K：per-seat 发言活动投影（闸门冷却修正 + 评估语境 your_activity 注入）。
	activities := make(map[string]SeatActivity, len(seats))
	for _, s := range seats {
		activities[s.ParticipantID] = seatActivityOf(histEnvs, s.ParticipantID)
	}
	// 附录 K 豁免面补全（2026-09-18 真机实证）：锚点消息 mosaic-todo 开口指派
	// 的负责人与 @点名同构直通——agent 消息从不携带 addressed_to，只看它会把
	// "发言发布任务"的责任人闸死（全员沉默、任务无人应答）。
	assignees := anchorTaskAssignees(anchor, histEnvs)
	evalUsage := map[string]*agent.Usage{}
	anchorThread := ""
	if anchor.ThreadID != nil {
		anchorThread = *anchor.ThreadID
	}
	// 相 1：全部评估并行跑完。座位间无依赖（不同 Profile/Session，thread 连续性
	// 互不干扰），本相纯适配器调用、零存储写——事件落账与 usage 汇总留在相 1.5/2
	// 串行做，四轮复审 #10 的 admission 语义不变。串行求和曾是 dogfood "非常慢"
	// 的最大头（3 座 ≈ 3×17s），并行后评估相墙钟 ≈ 最慢一座。
	type seatEval struct {
		seat   AgentSeat
		result agent.Result
		ms     int64
		ok     bool
	}
	evals := make([]seatEval, len(seats)) // 定址写：保座位序，相 2 记录顺序与串行版一致
	tPhase := time.Now()
	var wg sync.WaitGroup
	for i, seat := range seats {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 阶段信号（dogfood 静默期反馈）：评估启动即上"正在评估"——
			// intent.recorded 要等 gather 才批量落地，空窗期 UI 不该死寂。
			if e.cfg.OnDraft != nil {
				e.cfg.OnDraft(roomID, seat.ParticipantID, agent.DraftUpdate{Kind: "stage", Stage: "evaluating"})
			}
			tEval := time.Now()
			// 附录 K：逐座位注入 your_activity（浅拷贝共享 Inline + 本座活动状态——
			// "你上波已发言/距上次发言隔几条"是模型自决沉默的事实锚点）。activities
			// 预计算后只读，并行安全。
			seatCtx := taskContext
			if act, ok := activities[seat.ParticipantID]; ok {
				inline := make(map[string]any, len(taskContext.Inline)+1)
				for k, v := range taskContext.Inline {
					inline[k] = v
				}
				inline["your_activity"] = act
				seatCtx = agent.Context{Inline: inline, ReceiptRef: taskContext.ReceiptRef}
			}
			intentResult, err := e.runTask(ctx, seat.Profile, seat.ParticipantID, agent.Task{
				TaskID:        e.cfg.NewID("tsk"),
				Kind:          agent.KindEvaluateIntent,
				ParticipantID: seat.ParticipantID,
				RoomID:        roomID,
				ThreadID:      anchorThread,
				Epoch:         roundID,
				Purpose:       agent.PurposeRoomChat,
				Context:       seatCtx,
			})
			if err != nil {
				if ctx.Err() == nil { // 取消路径静默——gather 后统一判定整波中止
					e.warn(roomID, "意图评估失败，跳过该座", "seat", seat.ParticipantID, "err", err)
					e.seatStatus(roomID, seat.ParticipantID, "eval_failed", err.Error())
				}
				return
			}
			evals[i] = seatEval{seat: seat, result: intentResult, ms: msSince(tEval), ok: true}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, 0, false // Close/取消：整波中止
	}
	timing.EvalTotalMs = msSince(tPhase) // 评估相墙钟（并行后 = max 而非 Σ）
	kept := evals[:0]
	for _, ev := range evals {
		if !ev.ok {
			continue
		}
		evalUsage[ev.seat.ParticipantID] = ev.result.Usage
		timing.EvalMs[ev.seat.ParticipantID] = ev.ms
		kept = append(kept, ev)
	}
	evals = kept
	// 相 1.5：评估消耗入"现在"的账本。
	ledgerNow := baseLedger
	for _, u := range evalUsage {
		if u != nil {
			ledgerNow.Tokens += u.InputTokens + u.OutputTokens
		}
	}
	// 相 2：结构校验 + 全记录 + 意愿构建。
	for _, ev := range evals {
		intent, valid := intentFromData(ev.seat.ParticipantID, ev.result.Data)
		if !valid {
			// 结构校验失败即弃权（二轮审校 #8）：全记录（R-01）+ usage 入账（复审 #12）
			e.warn(roomID, "intent 结构非法，该座弃权", "seat", ev.seat.ParticipantID)
			invalid := e.newEnv(roomID, protocol.EventIntentRecorded,
				protocol.Actor{ParticipantID: ev.seat.ParticipantID, Kind: "agent"}, anchor.EventID, roundID,
				protocol.IntentRecordedPayload{
					IntentID:        e.cfg.NewID("int"),
					ParticipantID:   ev.seat.ParticipantID,
					Action:          "silent", // 弃权语义（schema 合法枚举），band=unranked
					ScoreBand:       "unranked",
					Selected:        false,
					PublicRationale: "intent 结构非法，弃权",
				})
			invalid.Metadata = intentMetadata(
				attention.Rejection{Reason: "invalid_intent_structure"}, false, ev.result.Usage)
			if _, err := e.append(ctx, invalid); err != nil {
				return nil, 0, false
			}
			silentCount++
			continue
		}
		intent.IntentID = e.cfg.NewID("int")
		// 自决判定：silent = 不回（记录在案，记分卡可查）；speak/react = 意愿
		selected := intent.Action == "speak" || intent.Action == "react"
		band, score, reason := "unranked", 0.0, ""
		if selected {
			cand := attention.Candidate{
				Intent: intent,
				Ctx: attention.ContextFeatures{
					ViewpointDiversity: ViewpointDiversityOf(histEnvs), // M3-4 结构投影接入（近期作者多样性）
					RecentFloorShare:   recentFloorShare(history, ev.seat.ParticipantID),
					RepetitionRisk:     RepetitionRiskOf(histEnvs, ev.seat.ParticipantID), // M3-4：撞车率高 → 排序降权
					DirectAddress:      directAddress(anchor, ev.seat.ParticipantID),
				},
			}
			score = attention.Score(cand, weights)
			band = attention.Band(score)
			// 附录 K 发言资格闸：speak 意愿之上叠确定性门槛（"必回"病理的兜底——
			// 豁免 = 点名/定向直通；上波发言者扣冷却分）。被闸 ≠ 否决意图：R-01
			// 全记录（selected=false + reason 分类），记分卡可见，人类 endorse 可翻转。
			if v := speakGatePass(e.speakGate(), intent.Scores, activities[ev.seat.ParticipantID],
				directAddress(anchor, ev.seat.ParticipantID) > 0 || assignees[ev.seat.ParticipantID]); !v.Pass {
				selected = false
				reason = v.Reason
			}
		}
		if !selected {
			silentCount++
		}
		recorded := e.newEnv(roomID, protocol.EventIntentRecorded,
			protocol.Actor{ParticipantID: ev.seat.ParticipantID, Kind: "agent"}, anchor.EventID, roundID,
			protocol.IntentRecordedPayload{
				IntentID:         intent.IntentID,
				ParticipantID:    intent.ParticipantID,
				Action:           intent.Action,
				Type:             intent.Type,
				PublicRationale:  truncate(intent.PublicRationale, 280),
				ScoreBand:        band,
				Selected:         selected,
				Endorsed:         false,
				UnselectedReason: reason,
			})
		recorded.Metadata = intentMetadata(attention.Rejection{Reason: reason}, selected, evalUsage[ev.seat.ParticipantID])
		appendedIntent, err := e.append(ctx, recorded)
		if err != nil {
			return nil, 0, false
		}
		if selected {
			willing = append(willing, willingIntent{
				intent:        intent,
				score:         score,
				band:          band,
				intentEventID: appendedIntent[0].EventID,
				addressed:     directAddress(anchor, ev.seat.ParticipantID) > 0,
			})
		}
	}
	// 相 3：发布顺序——@点名前置，其余记分卡分降序；平局按参与者字典序（确定性）。
	sort.SliceStable(willing, func(i, j int) bool {
		if willing[i].addressed != willing[j].addressed {
			return willing[i].addressed
		}
		if willing[i].score != willing[j].score {
			return willing[i].score > willing[j].score
		}
		return willing[i].intent.ParticipantID < willing[j].intent.ParticipantID
	})
	for i := range willing {
		willing[i].rank = i + 1
	}
	e.debug(roomID, "评估完成", "round", roundID,
		"evaluated", len(evals), "willing", len(willing), "silent", silentCount)
	return willing, silentCount, true
}

// intentMetadata 汇总未选原因与 usage（评估 usage 来自适配器自报，入账供 RebuildBudget 汇总）。
func intentMetadata(rejection attention.Rejection, selected bool, usage *agent.Usage) map[string]any {
	md := map[string]any{}
	if !selected && rejection.Reason != "" {
		md["unselected_reason"] = rejection.Reason
	}
	if usage != nil {
		md["usage"] = map[string]any{"input_tokens": usage.InputTokens, "output_tokens": usage.OutputTokens}
	}
	return md
}

type revealOutcome int

const (
	revealAbort revealOutcome = iota // 存储失败：中止本波（已提交事件构成可恢复状态）
	revealPublished
	revealRevoked
)

// lastMessage 历史中最新 message.posted（反应波锚点——人类或 agent）。0.6.10
// 审校 #7：跳过 system 消息——回房卡不抢占已排定回复的讨论锚点（线程内点名后
// 系统卡恰在反应窗口内到达时，round.opened 与回复仍指向原问题及线程）。
func lastMessage(events []StoredEvent) *protocol.Envelope {
	for i := len(events) - 1; i >= 0; i-- {
		env := events[i].Envelope
		if env.Type == protocol.EventMessagePosted && env.Actor.Kind != "system" {
			return &env
		}
	}
	return nil
}

// revealCandidate sequential 揭示链：发授（水位取当下）→ 生成 → 发布。
func (e *Engine) revealCandidate(ctx context.Context, roomID, roundID string, stimulus protocol.Envelope,
	sel attention.Selection, epoch int64, intentEventID string, taskContext agent.Context,
	policy chatGrantPolicy, timing *waveTiming) revealOutcome {

	version, err := e.cfg.Store.RoomVersion(ctx, roomID)
	if err != nil {
		return revealAbort
	}
	grantEnv, grantID, ok := e.issueGrant(ctx, roomID, roundID, sel, epoch, intentEventID, policy, version)
	if !ok {
		return revealAbort
	}
	tGen := time.Now()
	runCtx, cancel := context.WithCancel(ctx)
	attempt := generationAttempt{
		id:     e.cfg.NewID("run"),
		budget: agent.PrepareTaskBudget(runCtx, agent.Task{Purpose: agent.PurposeRoomChat}, 0),
	}
	results := make(chan generationOutcome, 1)
	go func() {
		draft, ok := e.runGenerate(runCtx, roomID, roundID, stimulus, sel, grantEnv, grantID, taskContext, policy, attempt)
		results <- generationOutcome{draft: draft, ok: ok}
	}()
	timer := time.NewTimer(policy.SpeechWait)
	defer timer.Stop()
	finish := func(outcome generationOutcome) revealOutcome {
		cancel()
		timing.GenerateMs[sel.ParticipantID] = msSince(tGen)
		if !outcome.ok {
			return revealRevoked
		}
		return e.publishMessage(ctx, roomID, roundID, stimulus, sel, grantEnv, grantID, outcome.draft, epoch, deferredPublishOptions{
			attemptID: attempt.id, hardDeadline: attempt.budget.Deadline,
			profile: e.profileOf(sel.ParticipantID), participantID: sel.ParticipantID,
		})
	}
	select {
	case outcome := <-results:
		return finish(outcome)
	case <-timer.C:
		select {
		case outcome := <-results:
			return finish(outcome)
		default:
		}
		speech := &deferredSpeech{
			roomID: roomID, roundID: roundID, attemptID: attempt.id, stimulus: stimulus, sel: sel,
			grantEnv: grantEnv, grantID: grantID, epoch: epoch, profile: e.profileOf(sel.ParticipantID),
			budget: attempt.budget, policy: policy, results: results, cancel: cancel,
		}
		if err := e.registerDeferredSpeech(ctx, speech); err != nil {
			cancel()
			e.warn(roomID, "发言让位登记失败", "round", roundID, "grant", grantID, "err", err)
			return revealAbort
		}
		timing.GenerateMs[sel.ParticipantID] = msSince(tGen)
		go e.waitDeferredSpeech(speech)
		return revealRevoked
	}
}

// issueGrant 发授：floor.granted，causation=该意愿 intent.recorded；水位取当下。
func (e *Engine) issueGrant(ctx context.Context, roomID, roundID string, sel attention.Selection,
	epoch int64, intentEventID string, policy chatGrantPolicy, watermark int64,
) (protocol.Envelope, string, bool) {

	grantID := e.cfg.NewID("grant")
	grant := e.newEnv(roomID, protocol.EventFloorGranted,
		protocol.Actor{ParticipantID: "par_system", Kind: "system"}, intentEventID, roundID,
		protocol.FloorGrantedPayload{
			GrantID:          grantID,
			RoundID:          roundID,
			ParticipantID:    sel.ParticipantID,
			Rank:             sel.Rank,
			ContextWatermark: int(watermark),
			Epoch:            int(epoch),
			ExpiresAt:        e.cfg.Now().Add(policy.GrantExpiry).UTC().Format(time.RFC3339Nano),
		})
	appended, err := e.append(ctx, grant)
	if err != nil {
		return protocol.Envelope{}, "", false
	}
	e.debug(roomID, "floor 已授予", "round", roundID, "grant", grantID,
		"participant", sel.ParticipantID, "epoch", epoch)
	return grant, appended[0].EventID, true
}

// runGenerate 生成：DraftUpdate 流经 OnDraft 透传；失败（非引擎关停）按
// generation_failed 撤销该授并返回 false（其余继续 AR-008）。
// v1.70 两段式历史查询（agent 侧 session_search 面）：模型自报需要更早语境
// （BlockHistoryRequest）→ 引擎执行房内检索（线性语义基准，与 /search 端点
// 同口径）→ 携结果重发一次生成；二段仍查询则按生成失败处理（环护栏）。
func (e *Engine) runGenerate(ctx context.Context, roomID, roundID string, stimulus protocol.Envelope,
	sel attention.Selection, grantEnv protocol.Envelope, grantID string,
	taskContext agent.Context, policy chatGrantPolicy, attempts ...generationAttempt) (agent.Result, bool) {

	generateThread := ""
	if stimulus.ThreadID != nil {
		generateThread = *stimulus.ThreadID
	}
	attemptID := e.cfg.NewID("run")
	budget := agent.PrepareTaskBudget(ctx, agent.Task{Purpose: agent.PurposeRoomChat}, 0)
	if len(attempts) > 0 {
		attemptID, budget = attempts[0].id, attempts[0].budget
	}
	mkTask := func(context agent.Context) agent.Task {
		return agent.Task{
			TaskID:        e.cfg.NewID("tsk"),
			Kind:          agent.KindGenerate,
			ParticipantID: sel.ParticipantID,
			RoomID:        roomID,
			ThreadID:      generateThread,
			Epoch:         roundID,
			Purpose:       agent.PurposeRoomChat,
			AttemptID:     attemptID,
			Deadline:      budget.Deadline,
			BudgetSource:  budget.BudgetSource,
			Grant: &agent.Grant{
				GrantID:    grantID,
				Rank:       sel.Rank,
				ViewCursor: "",
				Epoch:      0,
			},
			Context: context,
		}
	}
	fail := func(err error) (agent.Result, bool) {
		if ctx.Err() != nil {
			return agent.Result{}, false
		}
		e.warn(roomID, "生成失败，撤销该授", "round", roundID, "grant", grantID, "err", err)
		e.seatStatus(roomID, sel.ParticipantID, "generate_failed", err.Error())
		e.revoke(ctx, roomID, grantEnv.EventID, grantID, roundID, stimulus, "generation_failed", nil)
		return agent.Result{}, false
	}
	draftResult, err := e.runTask(ctx, e.profileOf(sel.ParticipantID), sel.ParticipantID, mkTask(taskContext))
	if err != nil {
		return fail(err)
	}
	if draftResult.Block == agent.BlockHistoryRequest {
		query, _ := draftResult.Data["history_query"].(string)
		history, hErr := e.roomHistory(ctx, roomID)
		if hErr != nil {
			return fail(fmt.Errorf("history_query 检索失败: %w", hErr))
		}
		hits := SearchMessages(history, query, "", "", 5)
		enriched := taskContext
		if enriched.Inline == nil {
			enriched.Inline = map[string]any{}
		}
		items := make([]map[string]any, 0, len(hits))
		for _, h := range hits {
			items = append(items, map[string]any{"event_id": h.EventID, "actor": h.Actor, "body": h.Body})
		}
		enriched.Inline["history_query_results"] = map[string]any{
			"query": query, "hits": items,
			"note": "检索结果（原文，非摘要）——基于这些结果撰写你的回复正文",
		}
		e.debug(roomID, "生成请求历史检索（两段式）", "round", roundID,
			"participant", sel.ParticipantID, "query", query, "hits", len(items))
		retry, rErr := e.runTask(ctx, e.profileOf(sel.ParticipantID), sel.ParticipantID, mkTask(enriched))
		if rErr != nil {
			return fail(rErr)
		}
		if retry.Block == agent.BlockHistoryRequest {
			return fail(fmt.Errorf("history_query 两段后仍查询（环护栏终止）：%q", query))
		}
		return retry, true
	}
	return draftResult, true
}

// publishMessage 正文发布：暂停/迟到围栏 + CAS 良性重试（四轮复审 #12）。
func (e *Engine) publishMessage(ctx context.Context, roomID, roundID string, stimulus protocol.Envelope,
	sel attention.Selection, grantEnv protocol.Envelope, grantID string, draft agent.Result, epoch int64, deferred ...deferredPublishOptions) revealOutcome {

	e.commitMu.RLock()
	defer e.commitMu.RUnlock()
	option := deferredPublishOptions{}
	if len(deferred) > 0 {
		option = deferred[0]
	}
	fresh, err := e.roomHistory(ctx, roomID)
	if err != nil {
		return revealAbort
	}
	if reason := e.publicationRejectReason(fresh, roundID, epoch, option); reason != "" {
		e.revoke(ctx, roomID, grantEnv.EventID, grantID, roundID, stimulus, reason, draft.Usage)
		return revealRevoked
	}
	e.materializeDeliverAssets(ctx, roomID, sel.ParticipantID, &draft)
	// RFC-0014 §2.7 透明纪律：doc_ops 与公开说明消息同波——文档事件先于正文
	// 落库（refs 卡片渲染时可解析），写面指令本身不进消息载荷（载荷是描述子
	// 封闭投影）。op 失败降级为跳过（不翻波）；围栏已过才代写——围栏违例不产
	// 生孤儿文档事件（CAS 重试期仍有迟到撤销窗口：文档事件已落而正文迟到——
	// 可接受的弱一致降级，反向（正文先文档后）会破坏 refs 解析序，不可取）。
	if raw, ok := draft.Data["doc_ops"]; ok {
		if refs := e.applyWaveDocOps(ctx, roomID, roundID, sel.ParticipantID, raw); len(refs) > 0 {
			draft.Data["refs"] = refs
		}
		delete(draft.Data, "doc_ops")
	}
	// RFC-0017 §4.3 表格侧车（doc_ops 同纪律）：sheet 修订先于正文落库，
	// sheet_ops 键不进消息载荷。
	if raw, ok := draft.Data["sheet_ops"]; ok {
		if refs := e.applyWaveSheetOps(ctx, roomID, roundID, sel.ParticipantID, raw); len(refs) > 0 {
			existing, _ := draft.Data["refs"].([]map[string]any)
			draft.Data["refs"] = append(existing, refs...)
		}
		delete(draft.Data, "sheet_ops")
	}
	msg := e.newEnv(roomID, protocol.EventMessagePosted,
		protocol.Actor{ParticipantID: sel.ParticipantID, Kind: "agent"}, grantEnv.EventID, roundID, draft.Data)
	msg.ThreadID = stimulus.ThreadID // 线程归属透传（agent-native：回复不丢线程）
	if draft.Usage != nil {
		msg.Metadata = map[string]any{
			"usage": map[string]any{
				"input_tokens":  draft.Usage.InputTokens,
				"output_tokens": draft.Usage.OutputTokens,
			},
		}
	}
	if len(deferred) > 0 && deferred[0].deferred {
		if msg.Metadata == nil {
			msg.Metadata = map[string]any{}
		}
		msg.Metadata["deferred_attempt_id"] = deferred[0].attemptID
		if deferred[0].path != "" {
			msg.Metadata["path"] = deferred[0].path
		}
		if deferred[0].scenario != "" {
			msg.Metadata["scenario"] = deferred[0].scenario
		}
	}
	// 副作用完成后、首次正文 CAS 前再做一次完整提交复核。
	fresh, err = e.roomHistory(ctx, roomID)
	if err != nil {
		return revealAbort
	}
	if reason := e.publicationRejectReason(fresh, roundID, epoch, option); reason != "" {
		e.revoke(ctx, roomID, grantEnv.EventID, grantID, roundID, stimulus, reason, draft.Usage)
		return revealRevoked
	}
	// 正文落库走 CAS：良性交错换期位重试，真迟到撤销。
	expected := expectedVersionOf(fresh)
	casCtx := ctx
	cancelCAS := context.CancelFunc(func() {})
	if !option.hardDeadline.IsZero() {
		casCtx, cancelCAS = context.WithDeadline(ctx, option.hardDeadline)
	}
	defer cancelCAS()
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := e.appendCAS(casCtx, msg, expected); err == nil {
			e.debug(roomID, "agent 发言已发布", "round", roundID, "grant", grantID,
				"participant", sel.ParticipantID, "event", msg.EventID)
			return revealPublished
		} else if errors.Is(err, context.DeadlineExceeded) || (!option.hardDeadline.IsZero() && !time.Now().Before(option.hardDeadline)) {
			e.revoke(ctx, roomID, grantEnv.EventID, grantID, roundID, stimulus, "hard_deadline", draft.Usage)
			return revealRevoked
		} else if !errors.Is(err, ErrVersionConflict) {
			return revealAbort
		}
		recheck, err := e.roomHistory(ctx, roomID)
		if err != nil {
			return revealAbort
		}
		if reason := e.publicationRejectReason(recheck, roundID, epoch, option); reason != "" {
			e.revoke(ctx, roomID, grantEnv.EventID, grantID, roundID, stimulus, reason, draft.Usage)
			return revealRevoked
		}
		expected = expectedVersionOf(recheck) // 良性交错：换新期位重试
	}
	e.warn(roomID, "正文 CAS 重试耗尽，波中止", "round", roundID, "grant", grantID)
	return revealAbort
}

// fenceViolated 迟到判定（fresh 重读后复用）：当前暂停 / 本波开启后出现过暂停 /
// 进入更新 epoch。
func (e *Engine) fenceViolated(events []StoredEvent, roundID string, openedSeq, epoch int64) bool {
	return roomPaused(events) || (openedSeq > 0 && pausedAfter(events, openedSeq)) || countRounds(events) > epoch
}

// expectedVersionOf CAS 期位：fresh 历史的最新 seq。
func expectedVersionOf(events []StoredEvent) int64 {
	if len(events) == 0 {
		return 0
	}
	return events[len(events)-1].Envelope.Seq
}

// appendCAS 条件追加：存储具备 CASStore 能力走乐观并发，否则普通追加（测试存储）。
func (e *Engine) appendCAS(ctx context.Context, env protocol.Envelope, expected int64) ([]protocol.Envelope, error) {
	if cas, ok := e.cfg.Store.(CASStore); ok {
		return cas.AppendEventsIf(ctx, []protocol.Envelope{env}, expected)
	}
	return e.append(ctx, env)
}

func (e *Engine) revoke(ctx context.Context, roomID, causationEventID, grantID, roundID string, stimulus protocol.Envelope, reason string, usage *agent.Usage) {
	revoked := e.newEnv(roomID, protocol.EventFloorRevoked,
		protocol.Actor{ParticipantID: "par_system", Kind: "system"}, causationEventID, roundID,
		protocol.FloorRevokedPayload{GrantID: grantID, Reason: reason})
	// 四轮复审 #13：被撤销的生成也已消耗 token——usage 入 metadata，
	// RebuildBudget 汇总 floor.revoked（否则账本永久漏计这批开销）。
	if usage != nil {
		revoked.Metadata = map[string]any{
			"usage": map[string]any{
				"input_tokens":  usage.InputTokens,
				"output_tokens": usage.OutputTokens,
			},
		}
	}
	_, _ = e.append(ctx, revoked)
}

// runTask 适配器任务执行（评估/生成共用；Supervisor 会话与进程组管理）。
func (e *Engine) runTask(ctx context.Context, profile agent.Profile, participantID string, task agent.Task) (agent.Result, error) {
	handle, err := e.cfg.Agents.Submit(ctx, profile, task)
	if err != nil {
		return agent.Result{}, fmt.Errorf("engine: submit %s: %w", task.Kind, err)
	}
	if e.cfg.OnDraft != nil {
		go func() {
			for update := range handle.Updates() {
				e.cfg.OnDraft(task.RoomID, participantID, update)
			}
		}()
	}
	result, err := handle.Result()
	if errors.Is(err, agent.ErrExecutionLate) {
		if confirmed, ok := handle.(agent.ExecutionConfirmationHandle); ok {
			result, _ = confirmed.ConfirmedResult()
		}
		if e.markAttemptStopped(task) {
			err = nil
		}
	}
	if errors.Is(err, agent.ErrCancelUnconfirmed) {
		if confirmed, ok := handle.(agent.ExecutionConfirmationHandle); ok {
			result, err = confirmed.ConfirmedResult()
		}
	}
	if err != nil {
		return agent.Result{}, fmt.Errorf("engine: result %s: %w", task.Kind, err)
	}
	e.debug(task.RoomID, "适配器任务完成", "task", task.TaskID, "kind", task.Kind,
		"participant", participantID)
	return result, nil
}

func (e *Engine) markAttemptStopped(task agent.Task) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, err := e.roomHistory(ctx, task.RoomID)
	if err != nil {
		return false
	}
	for _, run := range RunsOf(events) {
		if run.RunID != task.AttemptID {
			continue
		}
		if run.Status == "canceled" || run.Status == "unknown" {
			return true
		}
		if run.Status != "requested" && run.Status != "running" {
			return false
		}
		req := protocol.RunRequestedPayload{RunID: task.AttemptID, Assignee: task.ParticipantID}
		e.appendRunTerminal(ctx, task.RoomID, req, protocol.EventRunCanceled,
			mustJSON(protocol.RunCanceledPayload{RunID: task.AttemptID, Reason: "execution_stopped"}))
		return true
	}
	return false
}

func (e *Engine) profileOf(participantID string) agent.Profile {
	for _, seat := range e.seatsSnapshot() {
		if seat.ParticipantID == participantID {
			return seat.Profile
		}
	}
	return agent.Profile{}
}

// intentActionSet/intentTypeSet 适配器输出的合法枚举（RFC-0003 §3.1.2；
// 二轮审校 #8：未知枚举/非数值分数一律拒收）。
var intentActionSet = map[string]bool{
	"speak": true, "react": true, "fork": true, "summarize": true, "silent": true,
}

var intentTypeSet = map[string]bool{
	"answer": true, "extend": true, "challenge": true, "support": true,
	"question": true, "redirect": true, "synthesize": true,
}

// intentFromData 适配器 turn_intent 结果 → 域 Intent（严格校验：枚举合法、分数必为
// 数值且字段齐全；silent 允许省略 type/scores。校验失败返回 false——该座弃权）。
func intentFromData(participantID string, data map[string]any) (attention.Intent, bool) {
	action, _ := data["action"].(string)
	if !intentActionSet[action] {
		return attention.Intent{}, false
	}
	intentType, _ := data["type"].(string)
	if intentType == "" {
		if action != "silent" { // silent 可省略 type；其余必须有
			return attention.Intent{}, false
		}
	} else if !intentTypeSet[intentType] {
		return attention.Intent{}, false
	}
	rationale, _ := data["public_rationale"].(string)
	intent := attention.Intent{
		ParticipantID:   participantID,
		Action:          action,
		Type:            intentType,
		PublicRationale: rationale,
	}
	if action == "silent" {
		return intent, true
	}
	scores, ok := data["scores"].(map[string]any)
	if !ok {
		return attention.Intent{}, false
	}
	num := func(key string) (float64, bool) {
		v, ok := scores[key].(float64) // JSON 数值；字符串数字/布尔一律拒收
		return v, ok
	}
	relevance, okR := num("relevance")
	novelty, okN := num("novelty")
	urgency, okU := num("urgency")
	confidence, okC := num("confidence")
	if !okR || !okN || !okU || !okC {
		return attention.Intent{}, false // 缺字段/非数值不得默认 0
	}
	intent.Scores = attention.Scores{
		Relevance:  relevance,
		Novelty:    novelty,
		Urgency:    urgency,
		Confidence: confidence,
	}
	return intent, true
}

// recentFloorShare 该参与者最近发言占比（M1：全历史 agent 消息窗口）。
func recentFloorShare(history []StoredEvent, participantID string) float64 {
	total, mine := 0, 0
	for _, ev := range history {
		if ev.Envelope.Type != protocol.EventMessagePosted || ev.Envelope.Actor.Kind != "agent" {
			continue
		}
		total++
		if ev.Envelope.Actor.ParticipantID == participantID {
			mine++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(mine) / float64(total)
}

// directAddress 锚点是否 @点名该参与者（意愿排序前置与记分卡特征输入）。
func directAddress(stimulus protocol.Envelope, participantID string) float64 {
	var payload struct {
		AddressedTo []string `json:"addressed_to"`
	}
	if err := json.Unmarshal(stimulus.Payload, &payload); err != nil {
		return 0
	}
	for _, p := range payload.AddressedTo {
		if p == participantID {
			return 1.0
		}
	}
	return 0
}

func remainingTokens(ledger contextx.Ledger, limits contextx.Limits) int64 {
	if limits.MaxTokens <= 0 {
		return -1 // 不限
	}
	r := limits.MaxTokens - ledger.Tokens
	if r < 0 {
		return 0
	}
	return r
}

func (e *Engine) append(ctx context.Context, env protocol.Envelope) ([]protocol.Envelope, error) {
	appended, err := e.cfg.Store.AppendEvents(ctx, []protocol.Envelope{env})
	if err != nil {
		return nil, fmt.Errorf("engine: append %s: %w", env.Type, err)
	}
	return appended, nil
}

func (e *Engine) newEnv(roomID, typ string, actor protocol.Actor, causation, correlation string, payload any) protocol.Envelope {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{}`)
	}
	var causationPtr *string
	if causation != "" {
		causationPtr = &causation
	}
	var correlationPtr *string
	if correlation != "" {
		correlationPtr = &correlation
	}
	return protocol.Envelope{
		EventID:       e.cfg.NewID("evt"),
		TenantID:      e.cfg.Tenant,
		RoomID:        roomID,
		Type:          typ,
		SchemaVersion: 1,
		OccurredAt:    e.cfg.Clock(),
		Actor:         actor,
		CausationID:   causationPtr,
		CorrelationID: correlationPtr,
		Visibility:    protocol.Visibility{Kind: "public"},
		Payload:       raw,
		Metadata:      map[string]any{},
	}
}

func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

// capsuleMemoriesOf 已迁移 memoryedit.go（M3-3：编辑后视图 + 容量预算；
// v1.36 版本是死代码——声明"注入第八层"但从未被调用，v1.46 接线修复）。
