// Package kimi：native-kimi 适配器（RFC-0002 分级晋级：第二个真实适配器，M2 C 轨）。
// 对接 kimi -p <prompt> --output-format stream-json（官方命令参考钉住 -p 非交互语义与
// stream-json 行流；实证 kimi-code 0.39.1：meta system.version / assistant content /
// meta session.resume_hint 三类行——fixtures 钉版本，漂移由 conformance 暴露）。
// 会话连续性：resume_hint 捕获 session_id，后续任务以 -S <id> 恢复（实证 codeword 回忆）。
// 已知约束（实证 2026-08-31，传输面修订 2026-09-03）：-p 提示词只认 argv（"-p -"
// 不读 stdin），且 kimi 无 --input/文件通道（0.39.1 --help 实证）——提示词经
// sh -c 'exec "$@" -p "$(cat)"' 由 stdin 代入：宿主命令行长度恒定，Windows
// CreateProcess ≈32k 上限与曾经的 6000 rune 护栏均出局；残余物理边界是 Linux
// MAX_ARG_STRLEN（128KiB/参数），MaxPromptBytes 兜底 fail fast；
// 流式草稿的解法是 ACP 通道（kimi acp 已在官方命令面），登记为演进项。
// 权限面（v1.52 裁定核实："要么有 YOLO 模式，要么权限设置成 Full 级别"）：
// kimi 有 YOLO（-y/--yolo）与 --auto，但实证均与 -p 互斥（"Cannot combine
// --prompt with --yolo/--auto."）——无头 -p 形态自带审批语义（工具直接执行，
// 狗粮已证 web 抓取可用），无权限旗标可叠加，维持现状（-p 是唯一无头通道，
// 见上——无替代形态可换轨）。
// 2.x 适配（实证 2026-10-02，本机 0.39.1→2.1.1 升级后）：默认模型切到
// k3-256k，严格 JSON 契约任务的输出形状漂移首次在 kimi 上观测（意图评估的
// public_rationale 内嵌未转义直引号——ExtractJSON 报 invalid character '婚'，
// 座位整轮弃权）——补上与 minimax v1.69/zcode 同构的一次矫正重试（v1.69 裁定
// "codex/kimi 未观测不加重试"至此对 kimi 失效；codex 仍未观测、维持不重试）。
// 另：2.x 每次启动查更新（rollout.log 实证 Mosaic 的任务进程参与了用户 CLI 的
// 升级 rollout 判定）——env 置 KIMI_CODE_NO_AUTO_UPDATE/KIMI_CLI_NO_AUTO_UPDATE，
// 后台实例不触碰用户 CLI 的升级通道（桌面壳后台纪律：agent 进程零 UI 副作用）。
// 2.7.2 观测（实证 2026-11-21；当日 CLI 2.4.1→2.7.2、默认模型 k3.1-pro——
// thinking=high、26 工具、auto 权限）：研究型 generate 进入多步工具循环——资产
// 配置话题失败轮 3 步 17 次 WebSearch/FetchURL（65s）后第 4 步 LLM 请求 114s 无
// 响应，180s 适配器时限被击穿；同版本同日另一轮研究型 generate 3 步 11 次搜索
// 97s 成功（对照 10-07/10-08 的 2.1.1 实跑 generate 12s/24s）——非版本确定性
// 回归，是重任务叠加上游停滞的预算问题。且超时曾被误报 ErrStale（"stale
// grant"），掩盖真实死因。修复面：
// 超时/取消分流（execute/retryStrictTask——超时如实报"任务超时"，ErrStale 只留
// 给取消语义 RFC-0002 §3.1.6）+ 五家 generateInstruction 同步加硬预算条款
// （约 2 分钟含工具调用，超预算即以既有知识作答）。
package kimi

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	KimiPath  string        // 可执行路径（来自 harness 注册表）
	WorkDir   string        // 会话工作目录（kimi 无 -C 等价物：native 用进程 cwd，WSL 用 sh cd 包装）
	ExtraArgs []string      // 预留（-m <model> 等 per-Profile 覆盖）
	Timeout   time.Duration // 单任务超时（默认 120s）
	Execer    Execer        // 测试注入；nil 用真实进程执行
	// WSL 运行面（Windows 宿主）：非空 = KimiPath 是发行版内 Linux 路径，
	// 经 wsl.exe -d <WSLDistro> 包装执行。
	WSLDistro string
	WSLHome   string // 发行版内 HOME（宿主 HOME 不适用；由 harness.HostRunner.Home 解析）
	// MaxPromptBytes 提示词物理上限（默认 100KiB）：提示词经 sh "$(cat)" 代入发行版
	// 内 kimi argv，受 Linux MAX_ARG_STRLEN（128KiB/参数）约束——留边际 fail fast，
	// 胜过 OS exec 失败。这是物理边界而非策略闸（对照：旧 6000 rune 护栏防的是
	// Windows CreateProcess 命令行上限，stdin 传输已使其出局）。
	MaxPromptBytes int
	// EvalModel 评估任务专用模型（-m；空 = 与生成同模型）。dogfood 性能治理：
	// 评估输出仅几十 token，单座延迟瓶颈在模型档位——评估可降档、生成保持主模型。
	EvalModel string
	// Model 模型覆盖（v1.48：-m；空 = kimi config.toml 的 default_model——尊重
	// CLI 侧既有选择）。0.39.1 无思考强度面（thinking 内建于模型能力）。
	Model string
}

// Execer 进程执行抽象（UT 捕获/阻塞；生产为真实 kimi 子进程）。
// dir 为进程工作目录（kimi 无 -C 等价物——cwd 即会话工作区）；stdin 为提示词
// （经 sh "$(cat)" 代入 kimi argv）。
type Execer interface {
	Exec(ctx context.Context, argv []string, env []string, dir string, stdin string) (stdout string, exitCode int, err error)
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
	if cfg.MaxPromptBytes <= 0 {
		cfg.MaxPromptBytes = 100 * 1024
	}
	return &Adapter{cfg: cfg}
}

// Name 适配器名。
func (a *Adapter) Name() string { return "kimi" }

// Capabilities 能力声明（RFC-0002 §3.1.2）。
func (a *Adapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Streaming:      false, // stream-json 是转录事件流而非增量草稿（与 codex --json 同形态）
		CancelMode:     "interrupt",
		HistoryChannel: "structured_request",
		Continuity:     true,  // -S <session_id>
		UsageReporting: false, // stream-json 未见 usage 面（实证 0.39.1）：缺失记 unknown，不虚构
		Observe:        false,
		TaskRuns:       true, // M4-1：exec 进程可由 Mosaic 托管为长任务（结果回传房间）
		ReplyOrPass:    true, // M4-3：单次 reply-or-pass（限定路径）
		MemoryCuration: true, // v1.70：每波记忆评审（Hermes 同构自助策展）
	}
}

// Boot 建立逻辑会话（无进程：kimi -p 按任务拉起，会话身份 = session_id）。
func (a *Adapter) Boot(_ context.Context, _ agent.Profile) (agent.Session, error) {
	return &session{adapter: a}, nil
}

// session 逻辑会话：持有 session_id 实现跨任务连续性（RFC-0002 §3.2）。
type session struct {
	adapter *Adapter
	mu      sync.Mutex
	sessID  string
}

func (s *session) Run(ctx context.Context, task agent.Task) (agent.Handle, error) {
	if task.Kind == agent.KindObserve {
		return nil, fmt.Errorf("kimi: 不支持 observe（Capabilities.Observe=false）")
	}
	task, taskCtx, cancel := agent.WithTaskBudget(ctx, task, s.adapter.cfg.Timeout)
	h := &handle{done: make(chan struct{}), events: make(chan agent.ExecutionEvent, 256), runID: task.RoomID, attemptID: task.AttemptID}
	h.cancel = cancel
	go s.execute(ctx, taskCtx, task, h)
	return h, nil
}

func (s *session) Cancel(string) {}
func (s *session) Close()        {}

// execute 单任务执行：构建提示词 → execOnce（sh "$(cat)" 提示词代入 + -S 连续性）
// → 映射；严格 JSON 契约任务在输出形状失败时做一次矫正重试（minimax v1.69/zcode
// 同构——kimi 侧实证见包注释 2.x 适配段）。ctx 为父会话 ctx（引擎关停取消面），
// taskCtx 为带 Timeout 的任务 ctx——两者分流超时/取消语义（见下）。
func (s *session) execute(ctx, taskCtx context.Context, task agent.Task, h *handle) {
	defer close(h.done)
	defer close(h.events)
	defer func() {
		if s.adapter.cfg.WSLDistro != "" && taskCtx.Err() != nil {
			h.mu.Lock()
			h.stale = false
			h.err = fmt.Errorf("%w: kimi WSL guest 停止回执缺失", agent.ErrCancelUnconfirmed)
			h.mu.Unlock()
		}
	}()

	prompt, err := buildPrompt(task)
	if err != nil {
		h.err = err
		return
	}
	if n := len(prompt); n > s.adapter.cfg.MaxPromptBytes {
		h.err = fmt.Errorf("kimi: 提示词超单参数物理上限（%d > %d 字节，Linux MAX_ARG_STRLEN 128KiB 边界）：缩小上下文或走 ACP 通道", n, s.adapter.cfg.MaxPromptBytes)
		return
	}

	parsed, err := s.execOnce(taskCtx, task, prompt, h, "1")
	if err != nil {
		// 超时与取消分流（2026-11-21 真机实证：kimi 2.7.2 研究型生成的多步工具
		// 循环叠加上游 LLM 请求停滞，180s 时限被击穿后误报 stale grant——ErrStale
		// 专属 Cancel 后迟到拒绝语义（RFC-0002 §3.1.6），超时必须如实报超时）。
		// h.Cancel 取消 taskCtx 时同样落入超时分支，但 Result 以 stale 优先返回
		// ErrStale——取消语义不受分流影响。
		if taskCtx.Err() != nil && ctx.Err() == nil {
			h.err = fmt.Errorf("kimi: 任务超时（%s）：生成未在时限内完成——多步工具研究会击穿预算，缩减当轮工作量或换更快模型档位", s.adapter.cfg.Timeout)
			return
		}
		if taskCtx.Err() != nil {
			h.mu.Lock()
			h.stale = true // 引擎取消/关停：迟到拒绝语义不变
			h.mu.Unlock()
			return
		}
		h.err = err
		return
	}
	h.result, h.err = mapResult(task.Kind, parsed)
	if h.err != nil && strictJSONTask(task.Kind) && taskCtx.Err() == nil {
		h.result, h.err = s.retryStrictTask(ctx, taskCtx, task, prompt, h, h.err)
	}
	if h.err == nil && task.Kind == agent.KindGenerate && h.result.Block == agent.BlockPublicDraft {
		h.sanitizePublish() // history_request 非发布物，不过发布门
	}
}

// execOnce 单次 kimi -p 全链：argv 组装（-S 连续性）→ sh -c 'exec "$@" -p "$(cat)"'
// 包装（提示词走 stdin，kimi -p 不读 stdin 由 sh 代入 argv）→ 执行 → stream 解析 →
// 执行级错误检查（退出码/空输出）。映射级错误（mapResult）留给调用方。
func (s *session) execOnce(taskCtx context.Context, task agent.Task, prompt string, h *handle, callID string) (Parsed, error) {
	s.mu.Lock()
	sessID := s.sessID
	s.mu.Unlock()

	args := []string{s.adapter.cfg.KimiPath}
	args = append(args, s.adapter.cfg.ExtraArgs...)
	args = append(args, s.runtimeArgs(task)...)
	args = append(args, "--output-format", "stream-json")
	if sessID != "" {
		args = append(args, "-S", sessID) // 连续性（实证：-p 与 -S 可组合）
	}
	// 提示词传输（v1.41）：stdin + sh "$(cat)" 代入——宿主命令行恒定（曾经的 6000
	// rune 上限及其诱因 Windows CreateProcess ≈32k 出局）；$(cat) 剥除尾换行无害。
	argv := append([]string{"sh", "-c", `exec "$@" -p "$(cat)"`, "sh"}, args...)

	execer := s.execer()
	var parsed Parsed
	stdout, stderr := "", ""
	code := 0
	if streamer, ok := execer.(StreamingExecer); ok {
		var sequence uint64
		result, err := streamer.ExecStreaming(taskCtx, argv, s.envFor(), s.adapter.cfg.WorkDir, prompt, func(out StreamOutput) {
			if out.Stream != "stdout" {
				return
			}
			sequence++
			if out.EOF {
				h.emit(callID, agent.ExecutionObservation, "stdout_eof", sequence, "")
				return
			}
			for _, event := range consumeStreamLine(&parsed, out.Line) {
				h.emit(callID, event.kind, event.name, sequence, event.fingerprint, event.toolCallID)
			}
		})
		if err != nil {
			return parsed, fmt.Errorf("kimi: exec: %w", err)
		}
		stdout, stderr, code = result.Stdout, result.Stderr, result.ExitCode
	} else {
		var err error
		stdout, code, err = execer.Exec(taskCtx, argv, s.envFor(), s.adapter.cfg.WorkDir, prompt)
		if err != nil {
			return Parsed{}, fmt.Errorf("kimi: exec: %w", err)
		}
		parsed = ParseStream([]byte(stdout))
		h.emit(callID, agent.ExecutionObservation, "final_only", 1, "")
	}
	if parsed.SessionID != "" && parsed.SessionID != sessID {
		s.mu.Lock()
		s.sessID = parsed.SessionID
		s.mu.Unlock()
	}
	if code != 0 {
		diagnostic := stderr
		if diagnostic == "" {
			diagnostic = stdout
		}
		return parsed, fmt.Errorf("kimi: kimi 退出码 %d：%s", code, diagLineOf(diagnostic, 200))
	}
	if len(parsed.Messages) == 0 {
		return parsed, fmt.Errorf("kimi: 无 assistant 输出")
	}
	return parsed, nil
}

// retryStrictTask 矫正重试（一次，仅严格 JSON 契约任务）：minimax v1.69 真机实证
// 先例同构——模型把仲裁元任务当作房间任务执行或输出形状漂移（kimi 2.x 实证：
// JSON 串内嵌未转义直引号）时，矫正追记附在原提示词之后（同会话：模型可见自己
// 的跑偏输出），恢复该座位；仍失败则保留末次错误并附输出首行，排障不再依赖
// CLI 侧转录。kimi 无 usage 面（UsageReporting=false），无两跳合计入账问题。
func (s *session) retryStrictTask(ctx, taskCtx context.Context, task agent.Task, prompt string, h *handle, firstErr error) (agent.Result, error) {
	second, err := s.execOnce(taskCtx, task, prompt+correctiveNote(task.Kind), h, "2")
	if err != nil {
		// 超时/取消分流同 execute（首段注释）：超时如实报，取消保留原语义。
		if taskCtx.Err() != nil && ctx.Err() == nil {
			return agent.Result{}, fmt.Errorf("kimi: 任务超时（%s）：矫正重试未在时限内完成", s.adapter.cfg.Timeout)
		}
		if taskCtx.Err() != nil {
			return agent.Result{}, err // 重试中取消：无结果可发布，错误即语义
		}
		return agent.Result{}, fmt.Errorf("kimi: %v；矫正重试执行失败：%v", firstErr, err)
	}
	res, mapErr := mapResult(task.Kind, second)
	if mapErr != nil {
		return agent.Result{}, fmt.Errorf("kimi: %v；重试后仍不可解析（模型输出首行：%s）",
			mapErr, firstLineOf(second.Messages[len(second.Messages)-1], 120))
	}
	return res, nil
}

// strictJSONTask 严格 JSON 契约任务（无散文回退）：输出形状失败可安全矫正重试。
func strictJSONTask(k agent.TaskKind) bool {
	return k == agent.KindEvaluateIntent || k == agent.KindEvaluateClosure || k == agent.KindReplyOrPass
}

// correctiveNote 矫正追记（重试提示词 = 原提示词 + 本段）。评估/收敛为英文指令面，
// reply_or_pass 为中文指令面——追记跟随各自指令语言（minimax/zcode 逐字同源）。
const correctiveNoteEval = `

CORRECTION: Your previous reply was not the required JSON object — you may have started answering or performing the discussion's task. This is an internal arbitration request, not a message to the room and not a task to do. Reply now with ONLY the required JSON object, nothing else.`

const correctiveNoteROP = `

矫正：你上一条回复不是所要求的 JSON 对象——你可能已经开始回答或执行讨论中的任务。这是内部决策请求，不是要发给房间的消息，也不是要执行的任务。现在只输出所要求的 JSON 对象，无其他文本。`

func correctiveNote(k agent.TaskKind) string {
	if k == agent.KindReplyOrPass {
		return correctiveNoteROP
	}
	return correctiveNoteEval
}

// sanitizePublish 发布边界：委托端口级共享门 agent.PublishGate（与 codex 同一套门）。
func (h *handle) sanitizePublish() {
	body, _ := h.result.Data["body"].(string)
	clean, rels, err := agent.PublishGate(body, h.result.Data["declared_relations"])
	if err != nil {
		h.err = fmt.Errorf("kimi: %w", err)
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

// runtimeArgs 运行参数（v1.48 设置面）：模型覆盖（-m）。评估任务优先级
// EvalModel > Model > CLI 默认（评估降档不被主模型覆盖吞掉）。
func (s *session) runtimeArgs(task agent.Task) []string {
	model := s.adapter.cfg.Model
	if task.Kind == agent.KindEvaluateIntent && s.adapter.cfg.EvalModel != "" {
		model = s.adapter.cfg.EvalModel
	}
	if model != "" {
		return []string{"-m", model}
	}
	return nil
}

// envFor 按运行面构造子进程环境（native 用宿主 HOME；wsl 用发行版内 HOME）。
func (s *session) envFor() []string {
	if s.adapter.cfg.WSLDistro != "" {
		return kimiEnvWithHome(s.adapter.cfg.KimiPath, s.adapter.cfg.WSLHome)
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}
	return kimiEnvWithHome(s.adapter.cfg.KimiPath, home)
}

// kimiEnvWithHome 环境构造（native 与 WSL 共用，仅 HOME 来源不同）：
// PATH 前置可执行目录；HOME/KIMI_CODE_HOME 指向登录态所在；代理/CA 等网络配置
// 从宿主透传（与 codex 同口径：网络配置非凭据）；其余不透传。
// 2.x 起置 KIMI_CODE_NO_AUTO_UPDATE/KIMI_CLI_NO_AUTO_UPDATE（实证 2026-10-02
// rollout.log：Mosaic 的任务进程参与了用户 CLI 的升级 rollout 判定）——后台
// 实例不触碰用户 CLI 升级通道，桌面壳后台纪律：agent 进程零 UI 副作用。
func kimiEnvWithHome(kimiPath, home string) []string {
	if home == "" {
		home = "/root"
	}
	dir := kimiPath
	if i := strings.LastIndex(kimiPath, "/"); i > 0 {
		dir = kimiPath[:i]
	}
	env := []string{
		"PATH=" + dir + ":/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"KIMI_CODE_HOME=" + home + "/.kimi-code", // 登录态/配置所在（官方 data-locations 文档）
		"KIMI_CODE_NO_AUTO_UPDATE=1",
		"KIMI_CLI_NO_AUTO_UPDATE=1",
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
	done      chan struct{}
	cancel    context.CancelFunc
	events    chan agent.ExecutionEvent
	runID     string
	attemptID string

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

func (h *handle) ExecutionEvents() <-chan agent.ExecutionEvent { return h.events }

func (h *handle) emit(callID string, kind agent.ExecutionEventKind, name string, sequence uint64, fingerprint string, toolCallID ...string) {
	event := agent.ExecutionEvent{
		RunID: h.runID, AttemptID: h.attemptID, CallID: callID,
		Kind: kind, Name: name, Sequence: sequence, Fingerprint: fingerprint, ObservedAt: time.Now(),
	}
	if len(toolCallID) > 0 {
		event.ToolCallID = toolCallID[0]
	}
	select {
	case h.events <- event:
	default:
	}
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

// ---- stream-json 解析（fixtures 钉 schema）----

// Parsed 一次 kimi -p 的解析结果。
type Parsed struct {
	SessionID string   // meta session.resume_hint 的 session_id（连续性句柄）
	Messages  []string // assistant 文本（按出现序）
}

type streamLine struct {
	Role       string `json:"role"`
	Type       string `json:"type"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID string `json:"id"`
	} `json:"tool_calls"`
	// session.resume_hint 的 session_id 在顶层
	SessionID string `json:"session_id"`
}

type classifiedStreamEvent struct {
	kind        agent.ExecutionEventKind
	name        string
	toolCallID  string
	fingerprint string
}

// ParseStream 解析 kimi -p --output-format stream-json 的 JSONL 输出。
// 生产流式路径与整段降级路径共用同一行分类，stderr 不进入此解析面。
func ParseStream(raw []byte) Parsed {
	var out Parsed
	for _, line := range strings.Split(string(raw), "\n") {
		_ = consumeStreamLine(&out, line)
	}
	return out
}

func consumeStreamLine(out *Parsed, line string) []classifiedStreamEvent {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(line)))
	var ev streamLine
	if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &ev) != nil {
		return []classifiedStreamEvent{{kind: agent.ExecutionObservation, name: "parse_error", fingerprint: fingerprint}}
	}
	if ev.Role == "assistant" && len(ev.ToolCalls) > 0 {
		events := make([]classifiedStreamEvent, 0, len(ev.ToolCalls))
		for _, call := range ev.ToolCalls {
			if call.ID != "" {
				events = append(events, classifiedStreamEvent{kind: agent.ExecutionProgress, name: "tool_started", toolCallID: call.ID, fingerprint: fingerprint})
			}
		}
		if len(events) > 0 {
			return events
		}
	}
	switch {
	case ev.Role == "assistant" && ev.Content != "":
		out.Messages = append(out.Messages, ev.Content)
		return []classifiedStreamEvent{{kind: agent.ExecutionActivity, name: "assistant", fingerprint: fingerprint}}
	case ev.Role == "tool" && ev.ToolCallID != "":
		return []classifiedStreamEvent{{kind: agent.ExecutionProgress, name: "tool_finished", toolCallID: ev.ToolCallID, fingerprint: fingerprint}}
	case ev.Role == "meta" && ev.Type == "session.resume_hint" && ev.SessionID != "":
		out.SessionID = ev.SessionID
		return []classifiedStreamEvent{{kind: agent.ExecutionHeartbeat, name: ev.Type, fingerprint: fingerprint}}
	case ev.Role == "meta" && ev.Type != "":
		return []classifiedStreamEvent{{kind: agent.ExecutionHeartbeat, name: ev.Type, fingerprint: fingerprint}}
	default:
		return []classifiedStreamEvent{{kind: agent.ExecutionObservation, name: "unrecognized_event", fingerprint: fingerprint}}
	}
}

func firstLineOf(s string, max int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return capRunes(s, max)
}

func capRunes(s string, max int) string {
	if len([]rune(s)) > max {
		return string([]rune(s)[:max]) + "…"
	}
	return s
}

// diagLineOf 非零退出的诊断行选取：kimi 诊断走 stderr、以 "error:" 起行
// （0.39.1 实证：配额耗尽时合并流首行是无信息量的 meta 版本行，真实原因
// 在其后的 error: 行——此前取首行把诊断真相丢了，IT 报错只见 meta 行）。
// 无 error: 行时回退首行（既有行为）。
func diagLineOf(s string, max int) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); strings.HasPrefix(strings.ToLower(t), "error:") {
			return capRunes(t, max)
		}
	}
	return firstLineOf(s, max)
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
		return "", fmt.Errorf("kimi: 未知任务类型 %q", task.Kind)
	}
}

// mapResult 任务类型 → 端口结果块。校验口径与 codex 适配器对齐（最小结构检查 +
// 域层严格门：畸形 intent 由引擎弃权记录 R-01，不在适配器层变成任务失败）；
// 结构校验的端口级规范由 conformance 套件以 agent.ValidateBlock 独立复核。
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
			return agent.Result{}, fmt.Errorf("kimi: reply_or_pass 缺字段 action（speak|pass）")
		}
		if action == "speak" {
			body, _ := data["body"].(string)
			if strings.TrimSpace(body) == "" {
				return agent.Result{}, fmt.Errorf("kimi: reply_or_pass speak 缺正文")
			}
		}
		return agent.Result{Block: "reply_or_pass_decision", Data: data}, nil
	case agent.KindEvaluateIntent:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		action, _ := data["action"].(string)
		if action == "" {
			return agent.Result{}, fmt.Errorf("kimi: turn_intent 缺字段 %q", "action")
		}
		if action != "silent" {
			for _, field := range []string{"type", "scores"} {
				if _, ok := data[field]; !ok {
					return agent.Result{}, fmt.Errorf("kimi: turn_intent 缺字段 %q", field)
				}
			}
		}
		agent.CapIntentRationale(data) // 超长 rationale 截断保决策（与 codex/minimax 同口径）
		return agent.Result{Block: agent.BlockTurnIntent, Data: data}, nil
	case agent.KindGenerate:
		// 封闭 DTO 投影：模型输出只投影已知字段进 message.posted 载荷（附加键不透传）。
		// JSON 而无可用 body = 决策/内部件误入生成位（v1.69 狗粮实证事故链：silent
		// 意图 JSON 被散文回退原样发布进房间正文）——拒绝发布，不冒充发言；例外是
		// 自报 history_query（v1.70 两段式检索，引擎携结果重发）；纯散文仍走回退。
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
					}, nil
				}
				return agent.Result{}, fmt.Errorf("kimi: generate 输出为 JSON 但缺可用 body（不发布）")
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
			}, nil
		}
		// JSON 形状但解析失败：契约失败拒绝发布（座位失败可见）；纯散文回退。
		if agent.LooksLikeJSON(text) {
			return agent.Result{}, fmt.Errorf("kimi: generate 输出呈 JSON 形状但解析失败（不发布）")
		}
		// 纯文本回退：正文即发言
		return agent.Result{
			Block: agent.BlockPublicDraft,
			Data:  map[string]any{"body": text, "declared_relations": []any{}},
		}, nil
	case agent.KindReviewMemory:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		if data["ops"] == nil {
			data["ops"] = []any{}
		}
		return agent.Result{Block: agent.BlockMemoryOps, Data: data}, nil
	case agent.KindSummarize:
		if data, err := agent.ExtractJSON(text); err == nil {
			if data["cited_event_ids"] == nil {
				data["cited_event_ids"] = []any{}
			}
			return agent.Result{Block: agent.BlockGroundedSummary, Data: data}, nil
		}
		return agent.Result{
			Block: agent.BlockGroundedSummary,
			Data:  map[string]any{"summary": text, "cited_event_ids": []any{}},
		}, nil
	case agent.KindEvaluateClosure:
		data, err := agent.ExtractJSON(text)
		if err != nil {
			return agent.Result{}, err
		}
		return agent.Result{Block: agent.BlockClosureIntent, Data: data}, nil
	default:
		return agent.Result{}, fmt.Errorf("kimi: 未知任务类型 %q", kind)
	}
}

type processExecer struct{}

// Exec 返回 stdout+stderr 合并流（kimi 诊断走 stderr——官方文档；ParseStream 忽略非
// JSON 行）。卡死防御与 codex 同构：WaitDelay + POSIX 进程组击杀（sysproc_posix.go）。
// stdin（提示词）经 sh "$(cat)" 代入 kimi argv。
func (p *processExecer) Exec(ctx context.Context, argv []string, env []string, dir string, stdin string) (string, int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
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

// wslExecer 把任务交给发行版内执行：wsl.exe -d <distro> -- env -i K=V... sh -c cd 包装。
// env -i 口径与 codex 一致（复审 #7：发行版默认环境/WSLENV 透传不继承）。
type wslExecer struct {
	distro         string
	commandContext func(context.Context, string, ...string) *exec.Cmd
}

// wslArgs 构造 wsl.exe 参数（纯函数，UT 覆盖）：kimi 无 -C 等价物——
// 工作目录经 sh -c 'cd "$1" && shift && exec "$@"' 包装进入发行版内 Linux 路径。
// 实证 2026-09-01（openEuler-24.03）：`--` 剩余参数会被 wsl.exe 拼接后交发行版默认
// shell 解释——引号剥除、| 等元字符按 shell 语义执行，kimi -p 的提示词（含
// "speak|react|fork"、JSON 引号）必被毁掉（实测 exit 127，Kimi 每波意图评估静默失败）。
// `--exec` 绕过默认 shell 直 exec：参数边界完整保留，stdin 照常流动（中文+元字符
// 提示词真机验证完好）。
func wslArgs(distro string, env []string, dir string, argv []string) []string {
	args := make([]string, 0, 10+len(env)+len(argv))
	args = append(args, "-d", distro, "--exec", "env", "-i")
	args = append(args, env...)
	if dir != "" {
		args = append(args, "sh", "-c", `cd "$1" && shift && exec "$@"`, "sh", dir)
	}
	args = append(args, argv...)
	return args
}

func (w *wslExecer) Exec(ctx context.Context, argv []string, env []string, dir string, stdin string) (string, int, error) {
	// 网络配置改取发行版侧（同 codex 真机复现结论：宿主无代理变量 → 发行版内
	// CLI 直连被墙）。宿主侧同名键剥除，发行版登录环境白名单键注入。
	env = wslenv.MergeForWSL(env, wslenv.NetEnv(w.distro))
	cmd := exec.CommandContext(ctx, "wsl.exe", wslArgs(w.distro, env, dir, argv)...)
	cmd.Stdin = bytes.NewReader([]byte(stdin)) // 提示词（--exec stdin 直通，发行版内 sh $(cat) 代入）
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	cmd.WaitDelay = 10 * time.Second
	// 已知缺口同 codex：击杀 wsl.exe 不必然终止发行版内进程——Windows Job Object 属
	// M2 进程管理项；超时值内任务自行退出为主路径。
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
