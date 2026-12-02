// Package codex：native-codex 适配器（RFC-0002 原生适配首批）。
// 对接 codex exec --json（JSONL 事件流；实证 codex-cli 0.149.1，事件 schema 无稳定性
// 承诺——fixtures 钉版本，漂移由 conformance 测试暴露）。
// 已知缺口（实证 2026-08-28）：--output-schema 在当前 provider 组合下上游 400
// （text.format.schema 序列化 bug），结构化输出走提示词约束 + 本地提取校验。
package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/wslenv"
)

// Config 适配器配置。
type Config struct {
	CodexPath string        // 可执行路径（来自 harness 注册表）
	WorkDir   string        // 工作根（建议专用空目录：不给仓库/宿主内容；空 = 继承 cwd，不推荐）
	ExtraArgs []string      // 预留（-c model=... 等 per-Profile 覆盖）
	Timeout   time.Duration // 单任务超时（默认 120s）
	Execer    Execer        // 测试注入；nil 用真实进程执行
	// WSL 运行面（Windows 宿主）：非空 = CodexPath 是发行版内 Linux 路径，
	// 经 wsl.exe -d <WSLDistro> 包装执行（native exec 会启用即坏）。
	WSLDistro string
	WSLHome   string // 发行版内 HOME（宿主 HOME 不适用；由 harness.HostRunner.Home 解析）
	// EvalModel 评估任务专用模型（-m；空 = 与生成同模型）。dogfood 性能治理：
	// 评估输出仅几十 token，单座延迟瓶颈在模型档位——评估可降档、生成保持主模型。
	EvalModel string
	// Model 模型覆盖（v1.48：-m；空 = CLI config.toml 默认——尊重 CLI 侧既有选择）。
	Model string
	// ReasoningEffort 主思考强度（-c model_reasoning_effort=；空 = CLI 默认）。
	ReasoningEffort string
	// EvalReasoningEffort 内部评估任务专用强度（空 = 沿用 ReasoningEffort）。
	EvalReasoningEffort string
}

// Execer 进程执行抽象（UT 捕获/阻塞；生产为真实 codex 子进程）。
type Execer interface {
	Exec(ctx context.Context, argv []string, env []string, stdin string) (stdout string, exitCode int, err error)
}

// Adapter 实现 agent.Adapter。
type Adapter struct {
	cfg Config
}

// New 构造。
func New(cfg Config) *Adapter {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	return &Adapter{cfg: cfg}
}

// Name 适配器名。
func (a *Adapter) Name() string { return "codex" }

// Capabilities 能力声明（RFC-0002 §3.1.2）。
func (a *Adapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Streaming:      false, // exec 无流式（--json 事件流非增量草稿）
		CancelMode:     "interrupt",
		HistoryChannel: "structured_request",
		Continuity:     true, // resume <thread_id>
		UsageReporting: true, // turn.completed.usage
		Observe:        false,
		TaskRuns:       true, // M4-1：exec 进程可由 Mosaic 托管为长任务（结果回传房间）
		ReplyOrPass:    true, // M4-3：单次 reply-or-pass（限定路径）
		MemoryCuration: true, // v1.70：每波记忆评审（Hermes 同构自助策展）
	}
}

// Boot 建立逻辑会话（无进程：codex exec 按任务拉起，会话身份 = thread_id）。
func (a *Adapter) Boot(_ context.Context, _ agent.Profile) (agent.Session, error) {
	return &session{adapter: a}, nil
}

// session 逻辑会话：持有 thread_id 实现跨任务连续性（RFC-0002 §3.2）。
type session struct {
	adapter *Adapter
	mu      sync.Mutex
	thread  string
}

func (s *session) Run(ctx context.Context, task agent.Task) (agent.Handle, error) {
	if task.Kind == agent.KindObserve {
		return nil, fmt.Errorf("codex: 不支持 observe（Capabilities.Observe=false）")
	}
	h := &handle{done: make(chan struct{})}
	// ctx 与 cancel 同步接线：Cancel() 必须能立即杀掉在途任务（端口取消契约）
	task, taskCtx, cancel := agent.WithTaskBudget(ctx, task, s.adapter.cfg.Timeout)
	h.cancel = cancel
	go s.execute(ctx, taskCtx, task, h)
	return h, nil
}

func (s *session) Cancel(string) {}
func (s *session) Close()        {}

// execute 单任务执行：构建提示词 → codex exec [--json]（resume 连续性）→ 解析 → 映射。
func (s *session) execute(ctx, taskCtx context.Context, task agent.Task, h *handle) {
	defer close(h.done)
	defer func() {
		if s.adapter.cfg.WSLDistro != "" && taskCtx.Err() != nil {
			h.mu.Lock()
			h.stale = false
			h.err = fmt.Errorf("%w: codex WSL guest 停止回执缺失", agent.ErrCancelUnconfirmed)
			h.mu.Unlock()
		}
	}()

	prompt, err := buildPrompt(task)
	if err != nil {
		h.err = err
		return
	}

	s.mu.Lock()
	thread := s.thread
	s.mu.Unlock()

	// 权限面（负责人裁定 2026-09-04："要么有 YOLO 模式，要么权限设置成 Full 级别，
	// 名称不一样都得适配上"）：codex 的 Full = -s danger-full-access（exec 非交互下
	// 审批本就 never，sandbox 是唯一闸；v1.52 前为 read-only 会连网络一并封死）。
	// 实证 0.151 可跑通；resume 子命令不接受 -s（见下注），沙箱随会话首轮固定——
	// 首轮 Full 即全会话 Full。爆炸半径由 per-profile 工作目录（-C）与机主信任域承担。
	argv := []string{s.adapter.cfg.CodexPath, "exec", "--json", "--skip-git-repo-check", "-s", "danger-full-access"}
	argv = append(argv, s.adapter.cfg.ExtraArgs...)
	argv = append(argv, s.runtimeArgs(task)...)
	if s.adapter.cfg.WorkDir != "" {
		argv = append(argv, "-C", s.adapter.cfg.WorkDir) // 工作目录隔离（仅首轮）
	}
	if thread != "" {
		// 连续性：resume <thread_id>（子命令不接受 -s 与 -C——实证 resume 传 -C 即
		// exit 2 "unexpected argument"，沙箱/工作目录随会话首轮固定；-m/-c 接受，
		// 0.151/2026-09-03 实证）
		argv = []string{s.adapter.cfg.CodexPath, "exec", "resume", "--json", "--skip-git-repo-check", thread}
		argv = append(argv, s.runtimeArgs(task)...)
	}
	argv = append(argv, "-") // 提示词走 stdin：避免 argv 转义与长度问题

	stdout, code, execErr := s.execer().Exec(taskCtx, argv, s.envFor(), prompt)
	parsed, parseErr := ParseStream([]byte(stdout))
	if parsed.ThreadID != "" && parsed.ThreadID != thread {
		s.mu.Lock()
		s.thread = parsed.ThreadID
		s.mu.Unlock()
	}
	if taskCtx.Err() != nil {
		if ctx.Err() == nil && errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
			h.err = fmt.Errorf("codex: 任务超时（%s）：未在时限内收到 agent_message", s.adapter.cfg.Timeout)
		} else {
			h.mu.Lock()
			h.stale = true // 父上下文取消/主动取消：迟到拒绝，不冒充超时
			h.mu.Unlock()
		}
		return
	}
	if execErr != nil {
		h.err = fmt.Errorf("codex: exec: %w", execErr)
		return
	}
	if parseErr != nil {
		h.err = fmt.Errorf("codex: parse: %w", parseErr)
		return
	}
	if parsed.Err != "" {
		h.err = fmt.Errorf("codex: turn failed: %s", parsed.Err)
		return
	}
	if code != 0 {
		h.err = fmt.Errorf("codex: 退出码 %d", code)
		return
	}
	if len(parsed.Messages) == 0 {
		h.err = fmt.Errorf("codex: 无 agent_message 输出")
		return
	}
	h.result, h.err = mapResult(task.Kind, parsed)
	if h.err == nil && task.Kind == agent.KindGenerate && h.result.Block == agent.BlockPublicDraft {
		h.sanitizePublish() // history_request 非发布物，不过发布门
	}
}

// sanitizePublish 发布边界：委托端口级共享门 agent.PublishGate（规则库单一事实源，
// M2 C 轨上移；上限取 grant 宣告 ResponseCap 与适配器自身上限的较小者，见 Run）。
func (h *handle) sanitizePublish() {
	body, _ := h.result.Data["body"].(string)
	clean, rels, err := agent.PublishGate(body, h.result.Data["declared_relations"])
	if err != nil {
		h.err = fmt.Errorf("codex: %w", err)
		return
	}
	h.result.Data["body"] = clean
	h.result.Data["declared_relations"] = rels
}

func (s *session) execer() Execer {
	if s.adapter.cfg.Execer != nil {
		return s.adapter.cfg.Execer
	}
	if s.adapter.cfg.WSLDistro != "" {
		return &wslExecer{distro: s.adapter.cfg.WSLDistro}
	}
	return &processExecer{}
}

// runtimeArgs 运行参数：模型与思考强度共用端口层任务分类。内部评估任务
// 优先 EvalModel/EvalReasoningEffort，空值回退主配置；exec 与 resume 同口径。
func (s *session) runtimeArgs(task agent.Task) []string {
	var args []string
	model := agent.ModelForTask(task.Kind, s.adapter.cfg.Model, s.adapter.cfg.EvalModel)
	if model != "" {
		args = append(args, "-m", model)
	}
	effort := agent.ReasoningEffortForTask(task.Kind, s.adapter.cfg.ReasoningEffort, s.adapter.cfg.EvalReasoningEffort)
	if effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+effort)
	}
	return args
}

// envFor 按运行面构造子进程环境（native 用宿主 HOME；wsl 用发行版内 HOME）。
func (s *session) envFor() []string {
	if s.adapter.cfg.WSLDistro != "" {
		return codexEnvWithHome(s.adapter.cfg.CodexPath, s.adapter.cfg.WSLHome)
	}
	return codexEnv(s.adapter.cfg.CodexPath)
}

// handle 单任务句柄：同步等待结果；Cancel 置位后 Result 报 ErrStale。
type handle struct {
	done     chan struct{}
	once     sync.Once
	cancel   context.CancelFunc
	maxRunes int

	mu     sync.Mutex
	stale  bool
	result agent.Result
	err    error
}

func (h *handle) Updates() <-chan agent.DraftUpdate {
	ch := make(chan agent.DraftUpdate)
	close(ch) // 无草稿流能力（Capabilities.Streaming=false）
	return ch
}

func (h *handle) Cancel() {
	h.mu.Lock()
	h.stale = true
	h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
	}
}

func (h *handle) Result() (agent.Result, error) {
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	if errors.Is(h.err, agent.ErrCancelUnconfirmed) {
		return h.result, h.err
	}
	if h.stale {
		return agent.Result{}, agent.ErrStale
	}
	return h.result, h.err
}

// ---- 事件流解析（fixtures 钉 schema）----

// Parsed 一次 exec 的解析结果。
type Parsed struct {
	ThreadID string
	Messages []string // agent_message 文本（按完成序）
	Usage    *agent.Usage
	Err      string // error / turn.failed 的信息
}

type streamEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Item     *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Usage *struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
	Message string `json:"message"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// ParseStream 解析 codex exec --json 的 JSONL 输出；非 JSON 行忽略（stderr 混入等噪声）。
func ParseStream(raw []byte) (Parsed, error) {
	var out Parsed
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var ev streamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue // 未知/噪声行
		}
		switch ev.Type {
		case "thread.started":
			out.ThreadID = ev.ThreadID
		case "item.completed":
			if ev.Item != nil && ev.Item.Type == "agent_message" {
				out.Messages = append(out.Messages, ev.Item.Text)
			}
		case "turn.completed":
			if ev.Usage != nil {
				out.Usage = &agent.Usage{
					InputTokens:  ev.Usage.InputTokens,
					OutputTokens: ev.Usage.OutputTokens,
					Model:        "codex",
				}
			}
		case "error":
			out.Err = ev.Message
		case "turn.failed":
			if out.Err == "" && ev.Error != nil {
				out.Err = ev.Error.Message
			}
		}
	}
	return out, nil
}

// ExtractJSON 委托端口级共享实现 agent.ExtractJSON（M2 C 轨上移，供全部 CLI 适配器
// 共用）；保留本包符号以维持既有调用与测试面不变。
func ExtractJSON(text string) (map[string]any, error) {
	return agent.ExtractJSON(text)
}

// ---- 提示词与结果映射 ----

const intentInstruction = `You are a participant in an ongoing group chat. You have just observed the latest messages. Decide whether to reply; staying silent is a valid, often good choice — reply only when you have something to add.
Most messages in a busy group chat do not need YOUR reply — silence is the norm, not the exception. Speak when: you are directly addressed or asked; the topic is squarely your expertise; you can correct an error or add substance others missed. If your_activity shows you spoke recently, hold back unless addressed — let others take the floor.
Reply with ONLY a JSON object, no prose, no code fences:
{"action":"speak|react|fork|summarize|silent","type":"answer|extend|challenge|support|question|redirect|synthesize","public_rationale":"<=280 chars","scores":{"relevance":0.0-1.0,"novelty":0.0-1.0,"urgency":0.0-1.0,"confidence":0.0-1.0}}
This is an internal arbitration request, not a message to the room: never answer, perform, or start the discussion's tasks here — the only valid reply is the JSON decision above.`

const generateInstruction = `You are a participant in an ongoing group chat and have decided to reply.
Write your chat message directly below — concise, conversational, addressed to the room (no speeches, no meta commentary).
{{BUDGET}}
Reply with ONLY a JSON object, no prose, no code fences:
{"body":"your public message","declared_relations":[]}
The JSON must contain your public chat message in "body" — never an arbitration decision (action/silent/scores) or any other internal JSON.
If (and only if) the discussion clearly refers to earlier context you cannot see, reply {"history_query":"search phrase"} instead of a body — you will receive the matching room messages and retry once.
When you create or edit a document, narrate the change in "body" and add "doc_ops" in the same JSON (at most 8 ops): {"op":"create","title":"...","blocks":[{"type":"heading|paragraph|list|code|quote|hr","text":"..."}]} | {"op":"append","doc_id":"doc_...","blocks":[...]} | {"op":"replace_section","doc_id":"doc_...","heading":"<exact heading text>","blocks":[...]} | {"op":"insert_after","doc_id":"doc_...","block_id":"blk_...","blocks":[...]} | {"op":"delete_section","doc_id":"doc_...","heading":"<exact heading text>"}. Document excerpts in the context carry [block_id] prefixes; a section is a heading plus the blocks up to the next heading. Never emit doc_ops without explaining the change in "body". For heading blocks prefer "level" (1..6, default 2) over hand-written "#" prefixes; for code blocks prefer "lang" (e.g. "go") over hand-written fences. When you create or edit a spreadsheet, narrate the change in "body" and add "sheet_ops" in the same JSON (at most 8 ops): {"op":"create","title":"...","cells":[{"r":1,"c":1,"type":"text|number|bool|formula|null","text":"..."|...}]} | {"op":"add_sheet","doc_id":"doc_...","base_version":N,"name":"..."} | {"op":"set_cells","doc_id":"doc_...","base_version":N,"sheet_id":"sht_... (empty = first sheet)","cells":[...]} | {"op":"clear_range","doc_id":"doc_...","base_version":N,"range":{"r1":1,"c1":1,"r2":10,"c2":5}} | {"op":"insert_rows|insert_columns|delete_rows|delete_columns","doc_id":"doc_...","base_version":N,"at":N,"count":N}. Edit ops MUST carry the current "base_version" (the v-number in the spreadsheet excerpt header) and explicit coordinates. Formulas (e.g. "SUM(A1:B3)*2") are stored verbatim and evaluated by the server; supported functions: SUM, AVERAGE, MIN, MAX, COUNT, COUNTA, IF, ROUND. Never emit sheet_ops without explaining the change in "body".`

// reviewInstruction 每波记忆评审（v1.70，Hermes background_review 同构——
// 措辞三家同源；容量门在引擎侧，提示词只强调"先查清单再动笔"的策展纪律）。
const reviewInstruction = `You are the memory curator for this room. Review the wave transcript below and decide whether anything is worth persisting to the room's shared memory.
Worth saving: user preferences and standing expectations; local conclusions or decisions reached; durable facts about the room or its members; corrections to existing entries.
NOT worth saving: transient errors, one-off task narration, anything already captured, environment-specific failures the user can fix.
Memory is a small curated list under a hard character budget — prefer replace/remove over adding near-duplicates, and consult the current inventory (memory_inventory / memory_budget in the Stimulus) before writing.
Reply with ONLY a JSON object, no prose, no code fences:
{"ops":[{"action":"add","content":"..."},{"action":"replace","old_text":"<unique substring of an existing entry>","content":"..."},{"action":"remove","old_text":"<unique substring>"}],"public_rationale":"<=120 chars"}
Use {"ops":[],"public_rationale":"Nothing to save"} when nothing qualifies.`

const summarizeInstruction = `Summarize the discussion below faithfully.
Reply with ONLY a JSON object: {"summary":"...","cited_event_ids":["..."]}`

const closureInstruction = `Judge whether the discussion below has converged.
Reply with ONLY a JSON object: {"action":"conclude|object|abstain","rationale":"..."}`

// taskIdentity 任务身份要素（agent-native：模型必须能看到 receipt/grant/thread 身份，
// Context Receipt 才能证伪"给了什么上下文"；与七层组装的 charter/directive 对齐）。
func taskIdentity(task agent.Task) string {
	ident := map[string]any{
		"task_id":     task.TaskID,
		"room_id":     task.RoomID,
		"thread_id":   task.ThreadID,
		"receipt_ref": task.Context.ReceiptRef,
	}
	if task.Grant != nil {
		ident["grant_id"] = task.Grant.GrantID
		ident["rank"] = task.Grant.Rank
		ident["epoch"] = task.Grant.Epoch
	}
	raw, _ := json.Marshal(ident)
	return string(raw)
}

const charterNote = "Charter: deterministic attention arbitration selects speakers; no hidden reasoning; keep replies within the granted floor."

// ropInstruction 单次 reply-or-pass（M4-3 限定路径：仅点名单人/任务交付两场景）。
const ropInstruction = `你是群聊中被明确点名或被追问任务交付的 Agent。基于 Stimulus 语境一次性决定：公开回应（speak）或保持沉默（pass）。
只输出一个 JSON 对象，无其他文本：
{"action": "speak", "body": "公开回复正文（不超过 300 字）", "public_rationale": "为何回应"}
或
{"action": "pass", "public_rationale": "为何沉默（公开可见）"}
被点名且你能有效回答 → speak；问题与你无关或你无增值 → pass。不虚构、不引用语境之外的信息。`

func buildPrompt(task agent.Task) (string, error) {
	stimulus, _ := json.Marshal(task.Context.Inline)
	ident := taskIdentity(task)
	switch task.Kind {
	case agent.KindEvaluateIntent:
		return intentInstruction + "\n\n" + charterNote + "\nTask identity: " + ident + "\n\nStimulus: " + string(stimulus), nil
	case agent.KindGenerate:
		return agent.GenerateInstructionWithBudget(generateInstruction, task, time.Now()) + "\n\n" + charterNote + "\nTask identity: " + ident + "\n\nDiscussion: " + string(stimulus), nil
	case agent.KindSummarize:
		return summarizeInstruction + "\nTask identity: " + ident + "\n\nDiscussion: " + string(stimulus), nil
	case agent.KindEvaluateClosure:
		return closureInstruction + "\nTask identity: " + ident + "\n\nDiscussion: " + string(stimulus), nil
	case agent.KindReplyOrPass:
		return ropInstruction + "\nTask identity: " + ident + "\n\nStimulus: " + string(stimulus), nil
	case agent.KindReviewMemory:
		return reviewInstruction + "\nTask identity: " + ident + "\n\nStimulus: " + string(stimulus), nil
	default:
		return "", fmt.Errorf("codex: 未知任务类型 %q", task.Kind)
	}
}

// mapResult 任务类型 → 端口结果块（结构校验失败即任务失败，不虚构）。
func mapResult(kind agent.TaskKind, parsed Parsed) (agent.Result, error) {
	text := parsed.Messages[len(parsed.Messages)-1]
	switch kind {
	case agent.KindReplyOrPass:
		data, err := ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		action, _ := data["action"].(string)
		if action != "speak" && action != "pass" {
			return agent.Result{}, fmt.Errorf("codex: reply_or_pass 缺字段 action（speak|pass）")
		}
		if action == "speak" {
			body, _ := data["body"].(string)
			if strings.TrimSpace(body) == "" {
				return agent.Result{}, fmt.Errorf("codex: reply_or_pass speak 缺正文")
			}
		}
		return agent.Result{Block: "reply_or_pass_decision", Data: data, Usage: parsed.Usage}, nil
	case agent.KindEvaluateIntent:
		data, err := ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		action, _ := data["action"].(string)
		if action == "" {
			return agent.Result{}, fmt.Errorf("codex: turn_intent 缺字段 %q", "action")
		}
		// RFC-0003 §3.1.2：silent Intent 其余字段可选
		if action != "silent" {
			for _, field := range []string{"type", "scores"} {
				if _, ok := data[field]; !ok {
					return agent.Result{}, fmt.Errorf("codex: turn_intent 缺字段 %q", field)
				}
			}
		}
		agent.CapIntentRationale(data) // 超长 rationale 截断保决策（与 kimi/minimax 同口径）
		return agent.Result{Block: "turn_intent", Data: data, Usage: parsed.Usage}, nil
	case agent.KindGenerate:
		// 复审 #6：封闭 DTO——模型输出只投影已知字段进 message.posted 载荷，
		// 附加键（潜在的走私通道）不透传；declared_relations 非数组按缺省处理。
		// JSON 而无可用 body = 决策/内部件误入生成位（v1.69 狗粮实证事故链：silent
		// 意图 JSON 被散文回退原样发布进房间正文）——拒绝发布，不冒充发言；例外是
		// 自报 history_query（v1.70 两段式检索，引擎携结果重发）；纯散文仍走回退。
		// v1.76：JSON 形状但解析失败（真机实证 body 值内裸引号）先宽松修复重试；
		// 仍失败拒绝发布——JSON 原文冒充发言不可接受。
		text = agent.NormalizeGenerateJSON(text)
		if data, err := ExtractJSON(text); err == nil {
			body, _ := data["body"].(string)
			if strings.TrimSpace(body) == "" {
				if q, _ := data["history_query"].(string); strings.TrimSpace(q) != "" {
					return agent.Result{
						Block: agent.BlockHistoryRequest,
						Data:  map[string]any{"history_query": q},
						Usage: parsed.Usage,
					}, nil
				}
				return agent.Result{}, fmt.Errorf("codex: generate 输出为 JSON 但缺可用 body（不发布）")
			}
			relations, _ := data["declared_relations"].([]any)
			if data["declared_relations"] == nil {
				relations = []any{}
			}
			draft := map[string]any{"body": body, "declared_relations": relations}
			// RFC-0014 §2.7 侧车写面：doc_ops 过端口校验才投影（封闭 DTO——
			// 校验不过视为走私形状，丢弃不透传；引擎侧仍有二次校验）。
			if rawOps, ok := data["doc_ops"]; ok {
				if verr := agent.ValidateBlock(agent.BlockDocOps, map[string]any{"ops": rawOps}); verr == nil {
					draft["doc_ops"] = rawOps
				}
			}
			// RFC-0017 §4.3 表格侧车：sheet_ops 同纪律（端口校验过门才投影）。
			if rawSheetOps, ok := data["sheet_ops"]; ok {
				if verr := agent.ValidateBlock(agent.BlockSheetOps, map[string]any{"ops": rawSheetOps}); verr == nil {
					draft["sheet_ops"] = rawSheetOps
				}
			}
			return agent.Result{
				Block: "public_draft",
				Data:  draft,
				Usage: parsed.Usage,
			}, nil
		}
		// JSON 形状但解析失败：契约失败拒绝发布（座位失败可见）；纯散文回退。
		if agent.LooksLikeJSON(text) {
			return agent.Result{}, fmt.Errorf("codex: generate 输出呈 JSON 形状但解析失败（不发布）")
		}
		// 纯文本回退：正文即发言
		return agent.Result{
			Block: "public_draft",
			Data:  map[string]any{"body": text, "declared_relations": []any{}},
			Usage: parsed.Usage,
		}, nil
	case agent.KindReviewMemory:
		data, err := ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		if data["ops"] == nil {
			data["ops"] = []any{}
		}
		return agent.Result{Block: "memory_ops", Data: data, Usage: parsed.Usage}, nil
	case agent.KindSummarize:
		if data, err := ExtractJSON(text); err == nil {
			if data["cited_event_ids"] == nil {
				data["cited_event_ids"] = []any{}
			}
			return agent.Result{Block: "grounded_summary", Data: data, Usage: parsed.Usage}, nil
		}
		return agent.Result{
			Block: "grounded_summary",
			Data:  map[string]any{"summary": text, "cited_event_ids": []any{}},
			Usage: parsed.Usage,
		}, nil
	case agent.KindEvaluateClosure:
		data, err := ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		return agent.Result{Block: "closure_intent", Data: data, Usage: parsed.Usage}, nil
	default:
		return agent.Result{}, fmt.Errorf("codex: 未知任务类型 %q", kind)
	}
}

// codexEnv 构造子进程环境：PATH 前置可执行目录（nvm 布局：node 与 CLI 同目录）；
// 代理/CA 等网络配置从宿主透传（实证：本机经 127.0.0.1:7890 出网，剥掉即连不上 API；
// 这些是网络配置而非凭据——OQ-20 禁的是持有凭证与代理流量）；其余不透传（不携带
// Mosaic 自身密钥）。
func codexEnv(codexPath string) []string {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}
	return codexEnvWithHome(codexPath, home)
}

// codexEnvWithHome 环境构造核心（native 与 WSL 共用，仅 HOME 来源不同）。
func codexEnvWithHome(codexPath, home string) []string {
	if home == "" {
		home = "/root"
	}
	dir := codexPath
	if i := strings.LastIndex(codexPath, "/"); i > 0 {
		dir = codexPath[:i]
	}
	env := []string{
		"PATH=" + dir + ":/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"CODEX_HOME=" + home + "/.codex", // 登录态所在（实证）
	}
	for _, key := range []string{
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS",
	} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	return env
}

type processExecer struct{}

// Exec 返回 stdout+stderr 合并流：
// codex 的诊断信息（如 login status）可能走 stderr（实证），ParseStream 忽略非 JSON 行。
func (p *processExecer) Exec(ctx context.Context, argv []string, env []string, stdin string) (string, int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	// 卡死防御（实证）：超时只杀直接子进程，codex 的孙进程仍握管道会让 Wait 永挂；
	// WaitDelay 在进程退出后放弃残留 IO；POSIX 整组击杀见 sysproc_posix.go
	cmd.WaitDelay = 10 * time.Second
	applySysProc(cmd)
	if err := cmd.Start(); err != nil {
		return "", -1, err
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return combined.String(), ee.ExitCode(), nil
		}
		return combined.String(), -1, err
	}
	return combined.String(), 0, nil
}

// wslExecer 把任务交给发行版内执行：wsl.exe -d <distro> -- env K=V... <argv...>。
// env(1) 前缀语法避免 shell 引号问题；命令 stdout 原样字节流传回（UTF-16 只出现在
// wsl.exe 自身诊断输出，如 -l 列表——ParseStream 忽略非 JSON 行兜底）。
type wslExecer struct {
	distro string
}

// wslArgs 构造 wsl.exe 参数（纯函数，UT 覆盖）。
// env -i（复审 #7）：发行版默认环境（shell profile 注入 + WSLENV 透传）不在白名单内——
// 清空后仅保留显式注入的 K=V（PATH/HOME/CODEX_HOME/网络配置），白名单外环境不继承。
// --exec（实证 2026-09-01）：`--` 剩余参数被 wsl.exe 拼接后交发行版默认 shell 解释
// （引号剥除/元字符执行）；codex 此前仅因 argv 无元字符而幸免——stdin 提示词不受影响，
// 但统一走 --exec 直 exec 消除该隐患（stdin 经 --exec 照常流动，真机验证）。
func wslArgs(distro string, env []string, argv []string) []string {
	args := make([]string, 0, 5+len(env)+len(argv))
	args = append(args, "-d", distro, "--exec", "env", "-i")
	args = append(args, env...)
	args = append(args, argv...)
	return args
}

func (w *wslExecer) Exec(ctx context.Context, argv []string, env []string, stdin string) (string, int, error) {
	// 网络配置改取发行版侧（真机复现 2026-09-01：宿主（Windows）无代理变量，
	// 发行版内 codex 直连被墙 → 意图评估 180s 超时拖死整轮）。宿主侧同名键剥除
	//（loopback 语义不同），发行版登录环境白名单键注入。
	env = wslenv.MergeForWSL(env, wslenv.NetEnv(w.distro))
	cmd := exec.CommandContext(ctx, "wsl.exe", wslArgs(w.distro, env, argv)...)
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	cmd.WaitDelay = 10 * time.Second
	// 已知缺口（实证后补）：击杀 wsl.exe 不必然终止发行版内进程——Windows 侧
	// Job Object 归属 M2 进程管理项；超时值内任务自行退出为主路径。
	applySysProc(cmd) // Windows：不建控制台窗口（桌面壳防闪框）
	if err := cmd.Start(); err != nil {
		return "", -1, err
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return combined.String(), ee.ExitCode(), nil
		}
		return combined.String(), -1, err
	}
	return combined.String(), 0, nil
}
