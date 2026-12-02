// Package minimax：MiniMax Code CLI（mcode）适配器（M3-1 观测基座：第三真实适配器）。
// 对接 mcode exec --input - --output-format stream-json（实证 0.2.7：事件 schema 无上游
// 稳定性承诺——fixtures 钉版本，漂移由 conformance 暴露）。
// 会话连续性：session.started.sessionId（mvs_*），后续任务以 --session <id> 恢复
// （实证：跨任务回忆）；--session 与 --cwd 可共存（实证）。
// 提示词走 --input - stdin（实证读 stdin）——无 argv 长度上限，kimi -p 的
// MaxPromptRunes 护栏类问题在本面不存在。
// 权限面：--permission full（负责人裁定 2026-09-03："permission 没有 auto 档的
// 一律选 full 档"）。mcode 三档 smart/full/off 均无 auto：smart（默认）下网络
// 工具需 Runtime host 交互弹权限，无头 exec 无宿主 → web_fetch 结构性报
// HOST_CAPABILITY_UNAVAILABLE（v1.50 实证复现；full 下实抓 example.com 成功）。
// full = 全工具自动放行，爆炸半径由 per-profile scratch 工作目录（装配层隔离）
// 承担。kimi 有 auto 档但实证与 -p 互斥（"Cannot combine --prompt with --auto"）
// 维持现状；codex 为 sandbox 概念，不在本裁定域。
// 输出分流：机器输出 stdout / 诊断 stderr（实证 stderr 恒空——比 kimi 合流干净）。
package minimax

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
	McodePath string        // 可执行路径（来自 harness 注册表）
	WorkDir   string        // 工作目录（mcode 有 --cwd，无需 sh cd 包装）
	ExtraArgs []string      // 预留（--model provider/model 等 per-Profile 覆盖）
	Timeout   time.Duration // 单任务超时（默认 120s）
	Execer    Execer        // 测试注入；nil 用真实进程执行
	// WSL 运行面（Windows 宿主）：非空 = McodePath 是发行版内 Linux 路径，
	// 经 wsl.exe -d <WSLDistro> --exec 包装执行（v1.30 实证：`--` 拼接经默认
	// shell 解释会毁参数；--exec 直 exec 保参数边界，stdin 照通）。
	WSLDistro string
	WSLHome   string // 发行版内 HOME（登录态在 $HOME/.minimax——实证 cli-auth）
	// EvalModel 评估任务专用模型（--model provider/model；空 = 与生成同模型）。
	// dogfood 性能治理：评估输出仅几十 token，评估可降档、生成保持主模型。
	EvalModel string
	// Model 模型覆盖（--model provider/model；空 = CLI 默认）。
	Model string
	// ReasoningEffort 主思考强度（--effort；空 = CLI 默认；mcode 0.7.9 原生支持）。
	ReasoningEffort string
	// EvalReasoningEffort 内部评估任务专用强度（空 = 沿用 ReasoningEffort）。
	EvalReasoningEffort string
}

// Execer 进程执行抽象（UT 捕获/阻塞；生产为真实 mcode 子进程）。
type Execer interface {
	Exec(ctx context.Context, argv []string, env []string, stdin string) (stdout, stderr string, exitCode int, err error)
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
func (a *Adapter) Name() string { return "minimax" }

// Capabilities 能力声明（RFC-0002 §3.1.2）。
func (a *Adapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Streaming:      false, // stream-json 是转录事件流而非增量草稿（同 codex/kimi 面）
		CancelMode:     "interrupt",
		HistoryChannel: "structured_request",
		Continuity:     true, // --session <id>
		UsageReporting: true, // turn.completed.usage（含 cache/reasoning 细分）
		Observe:        false,
		TaskRuns:       true, // M4-1：exec 进程可由 Mosaic 托管为长任务（结果回传房间）
		ReplyOrPass:    true, // M4-3：单次 reply-or-pass（限定路径）
		MemoryCuration: true, // v1.70：每波记忆评审（Hermes 同构自助策展）
	}
}

// Boot 建立逻辑会话（无进程：mcode exec 按任务拉起，会话身份 = sessionId）。
func (a *Adapter) Boot(_ context.Context, _ agent.Profile) (agent.Session, error) {
	return &session{adapter: a}, nil
}

// session 逻辑会话：持有 sessionId 实现跨任务连续性（RFC-0002 §3.2）。
type session struct {
	adapter *Adapter
	mu      sync.Mutex
	sessID  string
}

func (s *session) Run(ctx context.Context, task agent.Task) (agent.Handle, error) {
	if task.Kind == agent.KindObserve {
		return nil, fmt.Errorf("minimax: 不支持 observe（Capabilities.Observe=false）")
	}
	h := &handle{done: make(chan struct{})}
	task, taskCtx, cancel := agent.WithTaskBudget(ctx, task, s.adapter.cfg.Timeout)
	h.cancel = cancel
	go s.execute(taskCtx, task, h)
	return h, nil
}

func (s *session) Cancel(string) {}
func (s *session) Close()        {}

// execute 单任务执行：构建提示词 → mcode exec（stdin 提示词 + --session 连续性）→
// 解析 → 映射；严格 JSON 契约任务在输出形状失败时做一次矫正重试（generate 位的
// 决策 JSON 形态同入，见 errGenerateNoBody）。
func (s *session) execute(taskCtx context.Context, task agent.Task, h *handle) {
	defer close(h.done)
	defer func() {
		if s.adapter.cfg.WSLDistro != "" && taskCtx.Err() != nil {
			h.mu.Lock()
			h.stale = false
			h.err = fmt.Errorf("%w: minimax WSL guest 停止回执缺失", agent.ErrCancelUnconfirmed)
			h.mu.Unlock()
		}
	}()

	prompt, err := buildPrompt(task)
	if err != nil {
		h.err = err
		return
	}

	parsed, err := s.execOnce(taskCtx, task, prompt)
	if err != nil {
		if taskCtx.Err() != nil {
			h.mu.Lock()
			h.stale = true // 取消/超时：不发布正文，语义同迟到拒绝
			h.mu.Unlock()
			return
		}
		h.err = err
		return
	}
	h.result, h.err = mapResult(task.Kind, parsed)
	if h.err != nil && taskCtx.Err() == nil && (strictJSONTask(task.Kind) || errors.Is(h.err, errGenerateNoBody)) {
		h.result, h.err = s.retryStrictTask(taskCtx, task, prompt, h.err, parsed)
	}
	if h.err == nil && task.Kind == agent.KindGenerate && h.result.Block == agent.BlockPublicDraft {
		h.sanitizePublish() // history_request 非发布物，不过发布门
	}
}

// execOnce 单次 mcode exec 全链：argv 组装（会话连续性）→ 执行 → stream 解析 →
// 执行级错误检查（退出码/run failed/空输出）。映射级错误（mapResult）留给调用方。
func (s *session) execOnce(taskCtx context.Context, task agent.Task, prompt string) (Parsed, error) {
	s.mu.Lock()
	sessID := s.sessID
	s.mu.Unlock()

	argv := []string{s.adapter.cfg.McodePath, "exec", "--permission", "full", "--output-format", "stream-json", "--input", "-"}
	argv = append(argv, s.adapter.cfg.ExtraArgs...)
	argv = append(argv, s.runtimeArgs(task)...)
	if s.adapter.cfg.WorkDir != "" {
		argv = append(argv, "--cwd", s.adapter.cfg.WorkDir) // 与 --session 可共存（实证）
	}
	if sessID != "" {
		argv = append(argv, "--session", sessID)
	}

	stdout, stderr, code, err := s.execer().Exec(taskCtx, argv, s.envFor(), prompt)
	if err != nil {
		return Parsed{}, fmt.Errorf("minimax: exec: %w", err)
	}
	parsed := ParseStream([]byte(stdout))
	if parsed.SessionID != "" && parsed.SessionID != sessID {
		s.mu.Lock()
		s.sessID = parsed.SessionID
		s.mu.Unlock()
	}
	if code != 0 {
		// 退出码错误的可观测性：流内 error 事件（run failed 真实原因）优先于
		// 首行截断——2026-09-17 实证退出码 4 时首行是无信息量的 exec.started，
		// 真因（"Runtime completed without a final assistant response"）在流尾
		// error 事件里；kimi v1.58 诊断行优先同构。
		if parsed.Err != "" {
			return parsed, fmt.Errorf("minimax: mcode 退出码 %d：run failed: %s", code, parsed.Err)
		}
		// stderr 首行次优先：2026-09-23 实证退出码 3（登录态过期）stdout 全空、
		// 真因只在 stderr（"Sign in to MiniMax to use Agent features"）——
		// 此前"诊断走 stderr 恒空"的假设被证伪，不再丢弃。
		if msg := firstLineOf(stderr, 200); msg != "" {
			return parsed, fmt.Errorf("minimax: mcode 退出码 %d：%s", code, msg)
		}
		return parsed, fmt.Errorf("minimax: mcode 退出码 %d：%s", code, firstLineOf(stdout, 200))
	}
	if parsed.Err != "" {
		return parsed, fmt.Errorf("minimax: run failed: %s", parsed.Err)
	}
	if len(parsed.Messages) == 0 {
		return parsed, fmt.Errorf("minimax: 无 agent_message 输出")
	}
	return parsed, nil
}

// errGenerateNoBody generate 位回决策 JSON（可解析但无可用 body）：发布门照旧拒绝
// （内部件不冒充发言），但该形态单独触发一次矫正重试——2026-11-23 真机实证：评估
// 与生成共用 CLI 会话，MiniMax 先在评估位误写了完整发言草稿（被矫正重试救回），
// 随后在生成位又答成决策 JSON（CLI 转录思考链："my previous turn's message was
// never delivered"），既有兜底（宽松引号修复/散文回退）都接不住，整轮发言丢失。
// 其它映射失败（解析失败等）维持不重试。
var errGenerateNoBody = errors.New("generate 输出为 JSON 但缺可用 body")

// retryStrictTask 矫正重试（一次）：严格 JSON 契约任务全量，外加 generate 位的
// 决策 JSON 形态（errGenerateNoBody）。v1.69 真机实证
// （2026-09-08 狗粮）——会话历史含强待办语境时，MiniMax 会把仲裁元任务当作房间
// 任务执行：评估提示词下直接交付报告正文（CLI 转录思考链明确"不要 JSON 包装"），
// 无 JSON 可提取，座位整轮弃权。矫正追记附在原提示词之后（同会话：模型可见自己
// 的跑偏输出），恢复该座位；仍失败则保留末次错误并附输出首行，排障不再依赖
// CLI 侧转录。kimi 同类输出形状失败已于 2.1.1 观测（2026-10-02 实证：k3-256k
// 输出内嵌未转义直引号），已补同构重试；codex 仍未观测，维持不重试（成本/时延纪律）。
func (s *session) retryStrictTask(taskCtx context.Context, task agent.Task, prompt string, firstErr error, first Parsed) (agent.Result, error) {
	second, err := s.execOnce(taskCtx, task, prompt+correctiveNote(task.Kind))
	if err != nil {
		if taskCtx.Err() != nil {
			return agent.Result{}, err // 重试中取消/超时：无结果可发布，错误即语义
		}
		return agent.Result{}, fmt.Errorf("minimax: %v；矫正重试执行失败：%v", firstErr, err)
	}
	res, mapErr := mapResult(task.Kind, second)
	if mapErr != nil {
		return agent.Result{}, fmt.Errorf("minimax: %v；重试后仍不可解析（模型输出首行：%s）",
			mapErr, firstLineOf(second.Messages[len(second.Messages)-1], 120))
	}
	res.Usage = sumUsage(first.Usage, second.Usage)
	return res, nil
}

// sumUsage 两跳消耗合计（重试不是免费的——账本按真实消耗入账）。
func sumUsage(a, b *agent.Usage) *agent.Usage {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	sum := *b
	sum.InputTokens += a.InputTokens
	sum.OutputTokens += a.OutputTokens
	return &sum
}

// strictJSONTask 严格 JSON 契约任务（无散文回退）：输出形状失败可安全矫正重试。
func strictJSONTask(k agent.TaskKind) bool {
	return k == agent.KindEvaluateIntent || k == agent.KindEvaluateClosure || k == agent.KindReplyOrPass
}

// correctiveNote 矫正追记（重试提示词 = 原提示词 + 本段）。评估/收敛为英文指令面，
// reply_or_pass 为中文指令面，generate 位决策 JSON 形态为英文指令面——追记跟随
// 各自指令语言。
const correctiveNoteEval = `

CORRECTION: Your previous reply was not the required JSON object — you may have started answering or performing the discussion's task. This is an internal arbitration request, not a message to the room and not a task to do. Reply now with ONLY the required JSON object, nothing else.`

const correctiveNoteROP = `

矫正：你上一条回复不是所要求的 JSON 对象——你可能已经开始回答或执行讨论中的任务。这是内部决策请求，不是要发给房间的消息，也不是要执行的任务。现在只输出所要求的 JSON 对象，无其他文本。`

func correctiveNote(k agent.TaskKind) string {
	switch k {
	case agent.KindReplyOrPass:
		return correctiveNoteROP
	case agent.KindGenerate:
		return correctiveNoteGenerate
	}
	return correctiveNoteEval
}

// correctiveNoteGenerate 生成位矫正追记（英文——跟随生成指令语言）：模型把内部
// 决策 JSON 当成了发言；追记点明"已有话语权、现在写发言本身"，并重申发言 JSON 形状。
const correctiveNoteGenerate = `

CORRECTION: Your previous reply was an internal decision JSON (action/scores/public_rationale), not your message. This is not a decision request — you already have the floor and must now write the message itself. Reply now with ONLY the message JSON: {"body":"your public message","declared_relations":[]}, adding doc_ops/sheet_ops in the same JSON only if you are editing a document or spreadsheet. Do not output a decision.`

// sanitizePublish 发布边界：先分离 mcode 交付附件，再委托端口级共享发布门。
func (h *handle) sanitizePublish() {
	body, _ := h.result.Data["body"].(string)
	text, assets, err := splitDeliverAssets(body)
	if err != nil {
		h.err = err
		return
	}
	clean, rels, err := agent.PublishGate(text, h.result.Data["declared_relations"])
	if err != nil {
		h.err = fmt.Errorf("minimax: %w", err)
		return
	}
	h.result.Data["body"] = clean
	h.result.Data["declared_relations"] = rels
	if len(assets) > 0 {
		h.result.Data["deliver_assets"] = assets
	}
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

// runtimeArgs 运行参数（v1.48 设置面）：模型覆盖（--model）。评估任务优先级
// EvalModel > Model > CLI 默认（评估降档不被主模型覆盖吞掉）。
func (s *session) runtimeArgs(task agent.Task) []string {
	var args []string
	model := agent.ModelForTask(task.Kind, s.adapter.cfg.Model, s.adapter.cfg.EvalModel)
	if model != "" {
		args = append(args, "--model", model)
	}
	effort := agent.ReasoningEffortForTask(task.Kind, s.adapter.cfg.ReasoningEffort, s.adapter.cfg.EvalReasoningEffort)
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return args
}

// envFor 按运行面构造子进程环境（native 用宿主 HOME；wsl 用发行版内 HOME）。
func (s *session) envFor() []string {
	if s.adapter.cfg.WSLDistro != "" {
		return mcodeEnvWithHome(s.adapter.cfg.McodePath, s.adapter.cfg.WSLHome)
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}
	return mcodeEnvWithHome(s.adapter.cfg.McodePath, home)
}

// mcodeEnvWithHome 环境构造（native 与 WSL 共用，仅 HOME 来源不同）：
// PATH 前置可执行目录（npm/nvm 布局：node 与 CLI 同目录）；登录态在
// $HOME/.minimax（实证 cli-auth），HOME 即锚点；代理/CA 等网络配置从宿主透传
// （与 codex/kimi 同口径：网络配置非凭据——OQ-20 禁的是持有凭证与代理流量）；
// 其余不透传。
func mcodeEnvWithHome(mcodePath, home string) []string {
	if home == "" {
		home = "/root"
	}
	dir := mcodePath
	if i := strings.LastIndex(mcodePath, "/"); i > 0 {
		dir = mcodePath[:i]
	}
	env := []string{
		"PATH=" + dir + ":/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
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

// handle 单任务句柄：同步等待结果；Cancel 置位后 Result 报 ErrStale。
type handle struct {
	done   chan struct{}
	cancel context.CancelFunc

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

// ---- stream-json 解析（fixtures 钉 schema；camelCase 键为 mcode 实证形状）----

// Parsed 一次 mcode exec 的解析结果。
type Parsed struct {
	SessionID string   // session.started.sessionId（连续性句柄）
	Messages  []string // item.completed(agent_message).content（按完成序）
	Usage     *agent.Usage
	Err       string // exec.failed / turn.failed / result.status 非 succeeded
}

type streamEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	Item      *struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	} `json:"item"`
	Usage *struct {
		InputTokens  int64 `json:"inputTokens"`
		OutputTokens int64 `json:"outputTokens"`
	} `json:"usage"`
	Result *struct {
		Status string `json:"status"`
	} `json:"result"`
	Message string `json:"message"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// ParseStream 解析 mcode exec --output-format stream-json 的 JSONL 输出；
// 非 JSON 行忽略（防御性：stderr 混入等噪声——实证 stderr 恒空，双保险）。
func ParseStream(raw []byte) Parsed {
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
		case "session.started":
			out.SessionID = ev.SessionID
		case "item.completed":
			if ev.Item != nil && ev.Item.Type == "agent_message" {
				out.Messages = append(out.Messages, ev.Item.Content)
			}
		case "turn.completed":
			if ev.Usage != nil {
				out.Usage = &agent.Usage{
					InputTokens:  ev.Usage.InputTokens,
					OutputTokens: ev.Usage.OutputTokens,
					Model:        "minimax",
				}
			}
		case "exec.failed", "turn.failed":
			if ev.Error != nil && ev.Error.Message != "" {
				out.Err = ev.Error.Message
			} else if ev.Message != "" {
				out.Err = ev.Message
			}
		case "exec.completed":
			// 泛化 status 不覆盖更早的 turn.failed/exec.failed 富错误（防御性
			// 保序：2026-11-21 真机退出码 4 只见 "status=failed"——原始流未留痕
			// 无法复核是否曾有富错误，但 2026-09-17 实证真因可在流尾 error 事件；
			// 同流两类并存时末尾泛化不得吞掉富信息）。
			if ev.Result != nil && ev.Result.Status != "" && ev.Result.Status != "succeeded" && out.Err == "" {
				out.Err = "status=" + ev.Result.Status
			}
		}
	}
	return out
}

func firstLineOf(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len([]rune(s)) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return s
}

// ---- 提示词与结果映射（与 codex/kimi 同一措辞——三适配器狗粮口径一致）----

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
// Context Receipt 才能证伪"给了什么上下文"）。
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
		return "", fmt.Errorf("minimax: 未知任务类型 %q", task.Kind)
	}
}

// mapResult 任务类型 → 端口结果块。校验口径与 codex/kimi 对齐（最小结构检查 +
// 域层严格门：畸形 intent 由引擎弃权记录 R-01，不在适配器层变成任务失败）。
func mapResult(kind agent.TaskKind, parsed Parsed) (agent.Result, error) {
	text := parsed.Messages[len(parsed.Messages)-1]
	switch kind {
	case agent.KindReplyOrPass:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		action, _ := data["action"].(string)
		if action != "speak" && action != "pass" {
			return agent.Result{}, fmt.Errorf("mcode: reply_or_pass 缺字段 action（speak|pass）")
		}
		if action == "speak" {
			body, _ := data["body"].(string)
			if strings.TrimSpace(body) == "" {
				return agent.Result{}, fmt.Errorf("mcode: reply_or_pass speak 缺正文")
			}
		}
		return agent.Result{Block: "reply_or_pass_decision", Data: data, Usage: parsed.Usage}, nil
	case agent.KindEvaluateIntent:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		action, _ := data["action"].(string)
		if action == "" {
			return agent.Result{}, fmt.Errorf("minimax: turn_intent 缺字段 %q", "action")
		}
		if action != "silent" {
			for _, field := range []string{"type", "scores"} {
				if _, ok := data[field]; !ok {
					return agent.Result{}, fmt.Errorf("minimax: turn_intent 缺字段 %q", field)
				}
			}
		}
		agent.CapIntentRationale(data) // 超长 rationale 截断保决策（IT 实证防回归）
		return agent.Result{Block: agent.BlockTurnIntent, Data: data, Usage: parsed.Usage}, nil
	case agent.KindGenerate:
		// 封闭 DTO 投影：模型输出只投影已知字段进 message.posted 载荷（附加键不透传）。
		// JSON 而无可用 body = 决策/内部件误入生成位（v1.69 狗粮实证：silent 意图 JSON
		// 被散文回退原样发布进房间正文）——拒绝发布，不冒充发言；例外是自报
		// history_query（v1.70 两段式检索，引擎携结果重发）；纯散文回复仍走回退。
		// v1.76：JSON 形状但解析失败（真机实证 body 值内裸引号致原文冒充发言）
		// 先宽松引号修复重试；仍失败拒绝发布。
		text = agent.NormalizeGenerateJSON(text)
		if data, err := agent.ExtractJSON(text); err == nil {
			body, _ := data["body"].(string)
			if strings.TrimSpace(body) == "" {
				if q, _ := data["history_query"].(string); strings.TrimSpace(q) != "" {
					return agent.Result{
						Block: agent.BlockHistoryRequest,
						Data:  map[string]any{"history_query": q},
						Usage: parsed.Usage,
					}, nil
				}
				return agent.Result{}, fmt.Errorf("minimax: %w（不发布）：%s", errGenerateNoBody, firstLineOf(text, 120))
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
				Block: agent.BlockPublicDraft,
				Data:  draft,
				Usage: parsed.Usage,
			}, nil
		}
		// JSON 形状但解析失败：契约失败拒绝发布（座位失败可见）；纯散文回退。
		if agent.LooksLikeJSON(text) {
			return agent.Result{}, fmt.Errorf("minimax: generate 输出呈 JSON 形状但解析失败（不发布）：%s", firstLineOf(text, 120))
		}
		// 纯文本回退：正文即发言
		return agent.Result{
			Block: agent.BlockPublicDraft,
			Data:  map[string]any{"body": text, "declared_relations": []any{}},
			Usage: parsed.Usage,
		}, nil
	case agent.KindReviewMemory:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		if data["ops"] == nil {
			data["ops"] = []any{}
		}
		return agent.Result{Block: agent.BlockMemoryOps, Data: data, Usage: parsed.Usage}, nil
	case agent.KindSummarize:
		if data, err := agent.ExtractJSON(text); err == nil {
			if data["cited_event_ids"] == nil {
				data["cited_event_ids"] = []any{}
			}
			return agent.Result{Block: agent.BlockGroundedSummary, Data: data, Usage: parsed.Usage}, nil
		}
		return agent.Result{
			Block: agent.BlockGroundedSummary,
			Data:  map[string]any{"summary": text, "cited_event_ids": []any{}},
			Usage: parsed.Usage,
		}, nil
	case agent.KindEvaluateClosure:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		return agent.Result{Block: agent.BlockClosureIntent, Data: data, Usage: parsed.Usage}, nil
	default:
		return agent.Result{}, fmt.Errorf("minimax: 未知任务类型 %q", kind)
	}
}

type processExecer struct{}

// Exec 返回 stdout（stream-json 协议流）与 stderr（诊断通道——退出码非零且流内
// 无 error 事件时是唯一真因载体，2026-09-23 登录过期实证；分流返回不合并）。
// 卡死防御与 codex/kimi 同构：WaitDelay + POSIX 进程组击杀（sysproc_posix.go）。
func (p *processExecer) Exec(ctx context.Context, argv []string, env []string, stdin string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	var out bytes.Buffer
	cmd.Stdout = &out
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	cmd.WaitDelay = 10 * time.Second
	applySysProc(cmd)
	if err := cmd.Start(); err != nil {
		return "", "", -1, err
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return out.String(), errBuf.String(), ee.ExitCode(), nil
		}
		return out.String(), errBuf.String(), -1, err
	}
	return out.String(), errBuf.String(), 0, nil
}

// wslExecer 把任务交给发行版内执行：wsl.exe -d <distro> --exec env -i K=V... <argv...>。
// --exec（v1.30 实证）：`--` 剩余参数经发行版默认 shell 解释（引号剥除/元字符执行），
// 直 exec 保参数边界；stdin（提示词）照常流动。env -i 口径与 codex/kimi 一致。
type wslExecer struct {
	distro string
}

// wslArgs 构造 wsl.exe 参数（纯函数，UT 覆盖）。mcode 自带 --cwd——无需 kimi 的
// sh -c 'cd' 包装，argv 直传。
func wslArgs(distro string, env []string, argv []string) []string {
	args := make([]string, 0, 5+len(env)+len(argv))
	args = append(args, "-d", distro, "--exec", "env", "-i")
	args = append(args, env...)
	return append(args, argv...)
}

func (w *wslExecer) Exec(ctx context.Context, argv []string, env []string, stdin string) (string, string, int, error) {
	// 网络配置改取发行版侧（同 codex 真机复现结论：宿主无代理变量 → 发行版内
	// CLI 直连被墙）。宿主同名键剥除，发行版登录环境白名单键注入。
	env = wslenv.MergeForWSL(env, wslenv.NetEnv(w.distro))
	cmd := exec.CommandContext(ctx, "wsl.exe", wslArgs(w.distro, env, argv)...)
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	var out bytes.Buffer
	cmd.Stdout = &out
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	cmd.WaitDelay = 10 * time.Second
	// 已知缺口同 codex/kimi：击杀 wsl.exe 不必然终止发行版内进程——Windows Job
	// Object 属 M2 进程管理项；超时值内任务自行退出为主路径。
	applySysProc(cmd) // Windows：不建控制台窗口（桌面壳防闪框）
	if err := cmd.Start(); err != nil {
		return "", "", -1, err
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return out.String(), errBuf.String(), ee.ExitCode(), nil
		}
		return out.String(), errBuf.String(), -1, err
	}
	return out.String(), errBuf.String(), 0, nil
}
