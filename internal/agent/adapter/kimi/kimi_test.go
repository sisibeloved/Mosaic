// UT 层：native-kimi 适配器——stream-json 解析（fixtures 钉 0.39.1）、传输契约
// （提示词走 stdin + sh "$(cat)" 代入、-S resume、-m 评估降档）、发布门委托、
// 提示词物理上限护栏、取消语义、conformance 套件（桩输出钉结构）。
// 真机三件套见 kimi_it_test.go（IT 层）。
package kimi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/agent/conformance"
)

// ---- Execer 捕获装置 ----

type capturedCall struct {
	argv     []string
	env      []string
	dir      string
	stdin    string
	deadline time.Time
}

type fakeExecer struct {
	mu      sync.Mutex
	calls   []capturedCall
	outputs []string // 按调用序返回预置 JSONL stdout
	code    int
	err     error
	block   bool // 阻塞至 ctx 取消（取消语义用）
}

func (f *fakeExecer) Exec(ctx context.Context, argv []string, env []string, dir string, stdin string) (string, int, error) {
	f.mu.Lock()
	idx := len(f.calls)
	deadline, _ := ctx.Deadline()
	f.calls = append(f.calls, capturedCall{argv: append([]string(nil), argv...), env: env, dir: dir, stdin: stdin, deadline: deadline})
	f.mu.Unlock()
	if f.block {
		<-ctx.Done()
		return "", -1, ctx.Err()
	}
	if f.err != nil {
		return "", f.code, f.err
	}
	if idx < len(f.outputs) {
		return f.outputs[idx], f.code, nil
	}
	return "", f.code, nil
}

func newTestAdapter(exec Execer) *Adapter {
	return New(Config{KimiPath: "/home/u/.kimi-code/bin/kimi", Execer: exec, Timeout: 30 * time.Second})
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("fixtures/" + name)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(raw)
}

// TestParseStreamFixtures：真实捕获的 stream-json（0.39.1）解析——assistant 文本与
// session_id（resume_hint）各自就位；噪声行跳过。
func TestParseStreamFixtures(t *testing.T) {
	p := ParseStream([]byte(readFixture(t, "stream-intent.jsonl")))
	if len(p.Messages) != 1 {
		t.Fatalf("intent fixture 应 1 条 assistant 消息，got %d", len(p.Messages))
	}
	data, err := agent.ExtractJSON(p.Messages[0])
	if err != nil {
		t.Fatalf("intent 正文应含 JSON: %v", err)
	}
	if data["action"] != "speak" {
		t.Fatalf("intent action = %v", data["action"])
	}
	if p.SessionID == "" || !strings.HasPrefix(p.SessionID, "session_") {
		t.Fatalf("应捕获 session_id：%q", p.SessionID)
	}

	g := ParseStream([]byte(readFixture(t, "stream-generate.jsonl")))
	if len(g.Messages) != 1 || !strings.Contains(g.Messages[0], "SQLite") {
		t.Fatalf("generate fixture 解析不符：%+v", g)
	}

	// 反例：无 assistant 行的合法流 → Messages 为空（不得虚构）
	none := ParseStream([]byte(readFixture(t, "stream-no-assistant.jsonl")))
	if len(none.Messages) != 0 {
		t.Fatalf("无 assistant 流应解析为空：%+v", none.Messages)
	}
}

// TestIntentMapping：桩输出映射 turn_intent 块（字段齐全，usage 为 nil——不虚构）。
func TestIntentMapping(t *testing.T) {
	exec := &fakeExecer{outputs: []string{readFixture(t, "stream-intent.jsonl")}}
	adapter := newTestAdapter(exec)
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-ut", Adapter: "kimi"})
	defer sess.Close()
	h, err := sess.Run(context.Background(), agent.Task{TaskID: "t1", Kind: agent.KindEvaluateIntent})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	res, err := h.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if res.Block != agent.BlockTurnIntent {
		t.Fatalf("block = %q", res.Block)
	}
	if err := agent.ValidateBlock(res.Block, res.Data); err != nil {
		t.Fatalf("端口级结构校验: %v", err)
	}
	if res.Usage != nil {
		t.Fatalf("kimi 无 usage 面，不得虚构：%+v", res.Usage)
	}
	// 传输契约（v1.41）：提示词走 stdin（sh "$(cat)" 代入），argv 恒定——不得
	// 携带提示词本体；旗标照旧 --output-format stream-json；提示词含任务身份。
	call := exec.calls[0]
	joined := strings.Join(call.argv, "\x00")
	if !strings.Contains(joined, `exec "$@" -p "$(cat)"`) ||
		!strings.Contains(joined, "--output-format\x00stream-json") {
		t.Fatalf("argv 契约不符：%v", call.argv)
	}
	if strings.Contains(joined, `"task_id":"t1"`) {
		t.Fatalf("提示词不得进 argv（Windows 命令行上限回归）：%v", call.argv)
	}
	if !strings.Contains(call.stdin, `"task_id":"t1"`) {
		t.Fatalf("提示词应经 stdin 携带任务身份：%q", call.stdin)
	}
}

// TestResumeArgv：首轮捕获 session_id 后，后续任务以 -S <id> 恢复（连续性）。
func TestResumeArgv(t *testing.T) {
	exec := &fakeExecer{outputs: []string{
		readFixture(t, "stream-intent.jsonl"),
		readFixture(t, "stream-generate.jsonl"),
	}}
	adapter := newTestAdapter(exec)
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-ut2", Adapter: "kimi"})
	defer sess.Close()

	h1, _ := sess.Run(context.Background(), agent.Task{TaskID: "t1", Kind: agent.KindEvaluateIntent})
	if _, err := h1.Result(); err != nil {
		t.Fatalf("result1: %v", err)
	}
	h2, _ := sess.Run(context.Background(), agent.Task{
		TaskID: "t2", Kind: agent.KindGenerate,
		Grant: &agent.Grant{GrantID: "g1", Rank: 1, Epoch: 1},
	})
	res2, err := h2.Result()
	if err != nil {
		t.Fatalf("result2: %v", err)
	}
	if res2.Block != agent.BlockPublicDraft {
		t.Fatalf("block = %q", res2.Block)
	}
	if len(exec.calls) != 2 {
		t.Fatalf("应 2 次调用：%d", len(exec.calls))
	}
	first := ParseStream([]byte(exec.outputs[0]))
	joined := strings.Join(exec.calls[1].argv, "\x00")
	if !strings.Contains(joined, "-S\x00"+first.SessionID) {
		t.Fatalf("第二次调用应携带 -S %s：%v", first.SessionID, exec.calls[1].argv)
	}
}

// TestGeneratePublishGate：发布门——秘密形状剔除 / 空正文拒发布 / 超限截断标注
// （与 codex 同一套 agent.PublishGate）。
func TestGeneratePublishGate(t *testing.T) {
	mkStream := func(text string) string {
		return `{"role":"meta","type":"system.version","version":"0.39.1"}` + "\n" +
			`{"role":"assistant","content":` + mustJSON(t, text) + `}` + "\n"
	}
	task := agent.Task{TaskID: "tg", Kind: agent.KindGenerate, Grant: &agent.Grant{GrantID: "g", Rank: 1, Epoch: 1}}

	t.Run("秘密剔除", func(t *testing.T) {
		exec := &fakeExecer{outputs: []string{mkStream(`正文 sk-abcdefghijklmnop1234 完`)}}
		sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p1", Adapter: "kimi"})
		defer sess.Close()
		h, _ := sess.Run(context.Background(), task)
		res, err := h.Result()
		if err != nil {
			t.Fatalf("result: %v", err)
		}
		body, _ := res.Data["body"].(string)
		if !strings.Contains(body, "[REDACTED]") || strings.Contains(body, "sk-") {
			t.Fatalf("秘密应替换为 [REDACTED]：%q", body)
		}
	})

	t.Run("空正文拒发布", func(t *testing.T) {
		// v1.69：JSON 而无可用 body（含纯空白）在映射层即拒绝——不再经散文回退
		// 把内部件形状送到发布门。产出等价（任务失败、零发布），归因更早更准。
		exec := &fakeExecer{outputs: []string{mkStream(`{"body":"   ","declared_relations":[]}`)}}
		sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p2", Adapter: "kimi"})
		defer sess.Close()
		h, _ := sess.Run(context.Background(), task)
		if _, err := h.Result(); err == nil || !strings.Contains(err.Error(), "缺可用 body") {
			t.Fatalf("空正文应拒发布：%v", err)
		}
	})
}

// TestPromptTooLargeGuard：提示词超单参数物理上限（Linux MAX_ARG_STRLEN 兜底）
// fail fast——物理边界而非策略闸。
func TestPromptTooLargeGuard(t *testing.T) {
	exec := &fakeExecer{}
	adapter := New(Config{KimiPath: "/x/kimi", Execer: exec, MaxPromptBytes: 16})
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p5", Adapter: "kimi"})
	defer sess.Close()
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-big", Kind: agent.KindEvaluateIntent})
	if _, err := h.Result(); err == nil || !strings.Contains(err.Error(), "单参数物理上限") {
		t.Fatalf("超上限应明确报错：%v", err)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("护栏应先于进程拉起：%d 次调用", len(exec.calls))
	}
}

// TestNoAssistantAndNonZeroExit：无 assistant 输出 / 非零退出均为任务失败（不虚构结果）。
func TestNoAssistantAndNonZeroExit(t *testing.T) {
	exec := &fakeExecer{outputs: []string{readFixture(t, "stream-no-assistant.jsonl")}}
	sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p6", Adapter: "kimi"})
	defer sess.Close()
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-na", Kind: agent.KindGenerate})
	if _, err := h.Result(); err == nil || !strings.Contains(err.Error(), "无 assistant 输出") {
		t.Fatalf("无 assistant 输出应失败：%v", err)
	}

	exec2 := &fakeExecer{outputs: []string{"Error: model not found\n"}, code: 1}
	sess2, _ := newTestAdapter(exec2).Boot(context.Background(), agent.Profile{ProfileID: "p7", Adapter: "kimi"})
	defer sess2.Close()
	h2, _ := sess2.Run(context.Background(), agent.Task{TaskID: "t-nz", Kind: agent.KindGenerate})
	if _, err := h2.Result(); err == nil || !strings.Contains(err.Error(), "退出码 1") {
		t.Fatalf("非零退出应失败：%v", err)
	}
}

// TestNonZeroExitSurfacesDiagLine：诊断行选取——stderr 的 "error:" 行优先于
// 合并流首行（0.39.1 实证：配额耗尽时首行是无信息量的 meta 版本行，真实
// 原因在 error: 行；取首行会把配额真相吞掉）。
func TestNonZeroExitSurfacesDiagLine(t *testing.T) {
	combined := "{\"role\":\"meta\",\"type\":\"system.version\",\"version\":\"0.39.1\"}\n" +
		"error: failed to run prompt: provider.auth_error: 403 You've reached your weekly (7-day) usage limit.\n"
	exec := &fakeExecer{outputs: []string{combined}, code: 1}
	sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p-diag", Adapter: "kimi"})
	defer sess.Close()
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-diag", Kind: agent.KindGenerate})
	_, err := h.Result()
	if err == nil {
		t.Fatal("非零退出应失败")
	}
	if !strings.Contains(err.Error(), "provider.auth_error") || strings.Contains(err.Error(), "system.version") {
		t.Fatalf("退出码错误应携带诊断行而非 meta 行：%v", err)
	}
}

// TestCancelBeforeResult：取消后 Result 返回 ErrStale（迟到拒绝语义）。
func TestCancelBeforeResult(t *testing.T) {
	exec := &fakeExecer{block: true}
	sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p8", Adapter: "kimi"})
	defer sess.Close()
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-cancel", Kind: agent.KindGenerate})
	h.Cancel()
	if _, err := h.Result(); !errors.Is(err, agent.ErrStale) {
		t.Fatalf("取消后应 ErrStale：%v", err)
	}
}

// TestTimeoutReportsTimeoutNotStale：超时（非取消）必须如实报"任务超时"——ErrStale
// 专属 Cancel 后迟到拒绝语义（RFC-0002 §3.1.6）。2026-11-21 真机实证：kimi 2.7.2
// 研究型 generate 多步工具循环叠加上游 LLM 请求停滞，180s 时限被击穿后超时被
// 误报 "agent: stale grant"，围栏失配的假象掩盖真实死因（排障被误导）。
func TestTimeoutReportsTimeoutNotStale(t *testing.T) {
	exec := &fakeExecer{block: true}
	adapter := New(Config{KimiPath: "/x/kimi", Execer: exec, Timeout: 40 * time.Millisecond})
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-to", Adapter: "kimi"})
	defer sess.Close()
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-timeout", Kind: agent.KindGenerate})
	_, err := h.Result()
	if err == nil {
		t.Fatal("超时应报错")
	}
	if errors.Is(err, agent.ErrStale) {
		t.Fatalf("超时不得冒充迟到拒绝（ErrStale）：%v", err)
	}
	if !strings.Contains(err.Error(), "任务超时") {
		t.Fatalf("错误应如实携带超时语义：%v", err)
	}
}

// TestGeneratePromptCarriesBudgetClause：generate 指令携带硬预算条款（五家同源
// 措辞，2026-11-21 加面）——无界工具研究会击穿 180s 适配器时限，条款钉"约 2 分钟
// 含工具、超预算以既有知识作答"。路由标记式逐字子串钉住，防措辞漂移。
func TestGeneratePromptCarriesBudgetClause(t *testing.T) {
	prompt, err := buildPrompt(agent.Task{TaskID: "t-budget", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatalf("buildPrompt: %v", err)
	}
	if !strings.Contains(prompt, "hard wall-clock budget") {
		t.Fatal("generate 指令应含硬预算条款（防多步工具研究击穿时限）")
	}
}

// TestWSLArgvShape：WSL 运行面的 argv 包装（纯函数钉住：--exec 直 exec + env -i 清空
// + cd 工作目录 + 内层 sh "$(cat)" 提示词代入）。--exec 是 2026-09-01 实证修复：
// `--` 剩余参数被 wsl.exe 拼接后交发行版默认 shell 解释（引号剥除/元字符执行），
// 含 | 与引号的脚本/提示词必被毁——一切参数必须作为单一 argv 元素原样存活，
// 提示词本体则根本不进 argv（stdin 传输，v1.41）。
func TestWSLArgvShape(t *testing.T) {
	inner := []string{"sh", "-c", `exec "$@" -p "$(cat)"`, "sh",
		"/home/u/.kimi-code/bin/kimi", "--output-format", "stream-json"}
	args := wslArgs("Ubuntu", []string{"HOME=/home/u", "PATH=/x:/bin"}, "/home/u/.mosaic/agent-work/prof_k", inner)
	want := []string{
		"-d", "Ubuntu", "--exec", "env", "-i",
		"HOME=/home/u", "PATH=/x:/bin",
		"sh", "-c", `cd "$1" && shift && exec "$@"`, "sh", "/home/u/.mosaic/agent-work/prof_k",
		"sh", "-c", `exec "$@" -p "$(cat)"`, "sh",
		"/home/u/.kimi-code/bin/kimi", "--output-format", "stream-json",
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("wslArgs = %v\n期望 %v", args, want)
	}
}

// TestConformanceSuite：桩输出按任务类型回合法块——kimi 适配器过 conformance 全套检查
// （RFC-0002 A-11 注册门禁；真机结构由 IT 三件套验证）。路由标记必须是现行指令的
// 逐字子串（v1.69 教训：旧标记 "decide whether to speak"/"granted the floor" 均已不在
// 指令中，generate 检查靠散文回退假绿——回退收紧后当场暴露）。
func TestConformanceSuite(t *testing.T) {
	// 按提示词内容识别任务类型（桩：模型面确定性代理）
	execFn := func(prompt string) string {
		var data string
		switch {
		case strings.Contains(prompt, "Decide whether to reply"):
			data = `{"action":"speak","type":"extend","public_rationale":"stub intent","scores":{"relevance":0.5,"novelty":0.5,"urgency":0.5,"confidence":0.5}}`
		case strings.Contains(prompt, "Write your chat message"):
			data = `{"body":"[kimi-stub] draft body","declared_relations":[]}`
		case strings.Contains(prompt, "Summarize the discussion"):
			data = `{"summary":"[kimi-stub] summary","cited_event_ids":[]}`
		case strings.Contains(prompt, "has converged"):
			data = `{"action":"abstain","rationale":"stub"}`
		default:
			data = `{"action":"silent"}`
		}
		return `{"role":"meta","type":"system.version","version":"0.39.1"}` + "\n" +
			`{"role":"assistant","content":` + mustJSON(t, data) + `}` + "\n" +
			`{"role":"meta","type":"session.resume_hint","session_id":"session_stub"}` + "\n"
	}
	conformance.Suite(t, New(Config{KimiPath: "/x/kimi", Execer: &promptExecer{fn: execFn}}))
}

// promptExecer 按提示词内容路由的桩（conformance 用）。
type promptExecer struct {
	fn func(prompt string) string
}

func (p *promptExecer) Exec(_ context.Context, argv []string, _ []string, _ string, stdin string) (string, int, error) {
	return p.fn(stdin), 0, nil
}

func mustJSON(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// 评估降档（dogfood 性能治理）：评估任务 argv 带 -m <EvalModel>，生成任务不带。
func TestEvalModelArgsOnlyForEval(t *testing.T) {
	out := `{"role":"assistant","content":"{\"action\":\"silent\"}"}` + "\n"
	exec := &fakeExecer{outputs: []string{out, out}}
	adapter := New(Config{KimiPath: "/bin/kimi", Execer: exec, Timeout: 30 * time.Second, EvalModel: "k2-fast"})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "kimi"})
	defer session.Close()
	run := func(kind agent.TaskKind) {
		h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: kind})
		if err != nil {
			t.Fatalf("run %s: %v", kind, err)
		}
		_, _ = h.Result()
	}
	run(agent.KindEvaluateIntent)
	run(agent.KindGenerate)
	if !hasArg(exec.calls[0].argv, "-m") || !hasArg(exec.calls[0].argv, "k2-fast") {
		t.Fatalf("评估任务应带降档模型：%v", exec.calls[0].argv)
	}
	if hasArg(exec.calls[1].argv, "-m") || hasArg(exec.calls[1].argv, "k2-fast") {
		t.Fatalf("生成任务不得带评估模型：%v", exec.calls[1].argv)
	}
}

func hasArg(argv []string, v string) bool {
	for _, a := range argv {
		if a == v {
			return true
		}
	}
	return false
}

// v1.69（2026-09-08 狗粮实证事故链，首发于 minimax）：generate 位回决策 JSON
// （无 body）曾被散文回退原样发布进房间正文——现在拒绝发布，不冒充发言。
func TestGenerateRejectsDecisionJSON(t *testing.T) {
	out := `{"role":"meta","type":"system.version","version":"0.39.1"}` + "\n" +
		`{"role":"assistant","content":"{\"action\":\"silent\",\"public_rationale\":\"已交付\"}"}` + "\n"
	exec := &fakeExecer{outputs: []string{out}}
	adapter := newTestAdapter(exec)
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "kimi"})
	defer sess.Close()
	h, err := sess.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, rerr := h.Result(); rerr == nil {
		t.Fatal("决策 JSON 误入 generate 位必须失败，不得发布")
	} else if !strings.Contains(rerr.Error(), "缺可用 body") {
		t.Fatalf("错误应指明缺可用 body：%v", rerr)
	}
}

// 评估/生成指令必须隔离元任务与房间任务（措辞与 codex/minimax 同源——三适配器
// 狗粮口径一致；conformance 桩路由标记同源于此）。
func TestPromptIsolatesArbitration(t *testing.T) {
	p, err := buildPrompt(agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent,
		Context: agent.Context{Inline: map[string]any{"k": "v"}}})
	if err != nil {
		t.Fatalf("buildPrompt: %v", err)
	}
	if !strings.Contains(p, "internal arbitration request") {
		t.Fatal("评估指令应声明内部仲裁语义（不执行房间任务）")
	}
	g, err := buildPrompt(agent.Task{TaskID: "t", Kind: agent.KindGenerate,
		Context: agent.Context{Inline: map[string]any{"k": "v"}}})
	if err != nil {
		t.Fatalf("buildPrompt: %v", err)
	}
	if !strings.Contains(g, "never an arbitration decision") {
		t.Fatal("生成指令应排除决策 JSON")
	}
}

// v1.70：记忆评审映射 + generate 位 history_query 两段式出口（与 codex/minimax 同口径）。
func TestMemoryReviewAndHistoryQuery(t *testing.T) {
	stream := `{"role":"meta","type":"system.version","version":"0.39.1"}` + "\n" +
		`{"role":"assistant","content":"{\"ops\":[{\"action\":\"add\",\"content\":\"用户偏好简短回复\"}],\"public_rationale\":\"沉淀\"}"}` + "\n"
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "kimi"})
	defer sess.Close()
	h, err := sess.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindReviewMemory})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	res, rerr := h.Result()
	if rerr != nil {
		t.Fatalf("result: %v", rerr)
	}
	if res.Block != agent.BlockMemoryOps || agent.ValidateBlock(res.Block, res.Data) != nil {
		t.Fatalf("memory_ops 映射不符: %+v", res)
	}
	if !adapter.Capabilities().MemoryCuration {
		t.Fatal("能力声明应含 MemoryCuration")
	}

	qstream := `{"role":"meta","type":"system.version","version":"0.39.1"}` + "\n" +
		`{"role":"assistant","content":"{\"history_query\":\"早期结论\"}"}` + "\n"
	exec2 := &fakeExecer{outputs: []string{qstream}}
	sess2, _ := newTestAdapter(exec2).Boot(context.Background(), agent.Profile{ProfileID: "p2", Adapter: "kimi"})
	defer sess2.Close()
	h2, _ := sess2.Run(context.Background(), agent.Task{TaskID: "t2", Kind: agent.KindGenerate})
	res2, err2 := h2.Result()
	if err2 != nil {
		t.Fatalf("history_query 不是错误: %v", err2)
	}
	if res2.Block != agent.BlockHistoryRequest || res2.Data["history_query"] != "早期结论" {
		t.Fatalf("history_request 块不符: %+v", res2)
	}
}

// kimiStream 构造一条 kimi -p stream-json 输出（meta 版本行 + assistant 内容 +
// resume_hint）。2.1.1 实证：行 schema 与 0.39.1 同构（新增 tool/tool_calls 角色行
// 被 ParseStream 跳过，不影响本结构）。
func kimiStream(t *testing.T, version, assistantText, sessionID string) string {
	t.Helper()
	out := `{"role":"meta","type":"system.version","version":` + mustJSON(t, version) + `}` + "\n" +
		`{"role":"assistant","content":` + mustJSON(t, assistantText) + `}` + "\n"
	if sessionID != "" {
		out += `{"role":"meta","type":"session.resume_hint","session_id":` + mustJSON(t, sessionID) + `}` + "\n"
	}
	return out
}

// TestEvalCorrectiveRetry（kimi 2.x 实证 2026-10-02：k3-256k 在严格 JSON 契约任务
// 输出内嵌未转义直引号——意图评估座位整轮弃权；minimax v1.69 先例同构）：首跳
// 散文 → 同会话矫正重试恢复座位；重试提示词 = 原提示词 + CORRECTION 追记，
// argv 以 -S 首跳 session_id 续接（模型可见自己的跑偏输出）。
func TestEvalCorrectiveRetry(t *testing.T) {
	prose := "Let me analyze this discussion first. The participants are debating the rollout plan and I think..."
	intentJSON := `{"action":"speak","type":"extend","public_rationale":"有实质补充","scores":{"relevance":0.8,"novelty":0.6,"urgency":0.4,"confidence":0.7}}`
	exec := &fakeExecer{outputs: []string{
		kimiStream(t, "2.1.1", prose, "sess_retry"),
		kimiStream(t, "2.1.1", intentJSON, "sess_retry"),
	}}
	sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p-retry", Adapter: "kimi"})
	defer sess.Close()
	h, err := sess.Run(context.Background(), agent.Task{TaskID: "t-retry", Kind: agent.KindEvaluateIntent})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	res, err := h.Result()
	if err != nil {
		t.Fatalf("矫正重试应恢复座位：%v", err)
	}
	if res.Block != agent.BlockTurnIntent {
		t.Fatalf("block = %q", res.Block)
	}
	if err := agent.ValidateBlock(res.Block, res.Data); err != nil {
		t.Fatalf("端口级结构校验: %v", err)
	}
	if len(exec.calls) != 2 {
		t.Fatalf("应恰好 2 次调用：%d", len(exec.calls))
	}
	if !strings.Contains(exec.calls[1].stdin, "CORRECTION") {
		t.Fatalf("重试提示词应含矫正追记：%q", exec.calls[1].stdin)
	}
	if !strings.Contains(strings.Join(exec.calls[1].argv, "\x00"), "-S\x00sess_retry") {
		t.Fatalf("重试应同会话续接（-S sess_retry）：%v", exec.calls[1].argv)
	}
	if res.Usage != nil {
		t.Fatalf("kimi 无 usage 面，重试不得虚构合计：%+v", res.Usage)
	}
}

// TestEvalRetryExhausted：两跳皆散文 → 保留末次错误并附输出首行（排障不再依赖
// CLI 侧转录）；重试仅一次，不得无限循环。
func TestEvalRetryExhausted(t *testing.T) {
	exec := &fakeExecer{outputs: []string{
		kimiStream(t, "2.1.1", "first prose answer without any JSON", "sess_x"),
		kimiStream(t, "2.1.1", "second prose answer still no JSON", "sess_x"),
	}}
	sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p-exh", Adapter: "kimi"})
	defer sess.Close()
	h, err := sess.Run(context.Background(), agent.Task{TaskID: "t-exh", Kind: agent.KindEvaluateIntent})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	_, err = h.Result()
	if err == nil || !strings.Contains(err.Error(), "重试后仍不可解析") {
		t.Fatalf("两跳皆失败应报重试耗尽：%v", err)
	}
	if !strings.Contains(err.Error(), "second prose answer") {
		t.Fatalf("错误应附末次输出首行：%v", err)
	}
	if len(exec.calls) != 2 {
		t.Fatalf("应恰好 2 次调用（重试仅一次）：%d", len(exec.calls))
	}
}

// TestGenerateNoCorrectiveRetry：generate 非严格 JSON 契约任务（裸引号由
// NormalizeGenerateJSON 宽松修复、纯散文有回退），映射层失败不做矫正重试
// （成本/时延纪律与 minimax/zcode 同口径）。用决策 JSON 误入生成位（映射层
// 必失败）钉住调用次数。
func TestGenerateNoCorrectiveRetry(t *testing.T) {
	exec := &fakeExecer{outputs: []string{
		kimiStream(t, "2.1.1", `{"action":"silent","public_rationale":"跑偏"}`, "sess_g"),
	}}
	sess, _ := newTestAdapter(exec).Boot(context.Background(), agent.Profile{ProfileID: "p-noretry", Adapter: "kimi"})
	defer sess.Close()
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-g", Kind: agent.KindGenerate,
		Grant: &agent.Grant{GrantID: "g", Rank: 1, Epoch: 1}})
	if _, err := h.Result(); err == nil {
		t.Fatal("决策 JSON 误入生成位应拒绝发布")
	}
	if len(exec.calls) != 1 {
		t.Fatalf("generate 不得矫正重试：%d 次调用", len(exec.calls))
	}
}

// TestEnvDisablesAutoUpdate（2.x 实证 rollout.log：Mosaic 的任务进程参与用户 CLI
// 升级 rollout 判定）：后台实例 env 恒置 NO_AUTO_UPDATE——桌面壳后台纪律，
// agent 进程不触碰用户 CLI 升级通道。
func TestEnvDisablesAutoUpdate(t *testing.T) {
	env := kimiEnvWithHome("/x/bin/kimi", "/home/u")
	joined := strings.Join(env, "\n")
	for _, key := range []string{"KIMI_CODE_NO_AUTO_UPDATE=1", "KIMI_CLI_NO_AUTO_UPDATE=1"} {
		if !strings.Contains(joined, key) {
			t.Fatalf("env 缺 %s：%v", key, env)
		}
	}
}

func TestCorrectiveRetryReusesCallerDeadline(t *testing.T) {
	intentJSON := `{"action":"silent","public_rationale":"ok"}`
	exec := &fakeExecer{outputs: []string{
		kimiStream(t, "2.7.2", "not json", "sess_budget"),
		kimiStream(t, "2.7.2", intentJSON, "sess_budget"),
	}}
	adapter := New(Config{KimiPath: "/x/kimi", Execer: exec, Timeout: 30 * time.Second})
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-budget", Adapter: "kimi"})
	defer sess.Close()
	deadline := time.Now().Add(90 * time.Second).Truncate(time.Second)
	h, err := sess.Run(context.Background(), agent.Task{
		TaskID: "t-budget", Kind: agent.KindEvaluateIntent,
		Deadline: deadline, BudgetSource: agent.BudgetSourceMissionContract,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Result(); err != nil {
		t.Fatalf("矫正重试应成功: %v", err)
	}
	if len(exec.calls) != 2 || !exec.calls[0].deadline.Equal(deadline) || !exec.calls[1].deadline.Equal(deadline) {
		t.Fatalf("首段/矫正必须共享调用方绝对期限: %+v", exec.calls)
	}
}

func TestGeneratePromptUsesCallerBudget(t *testing.T) {
	exec := &fakeExecer{outputs: []string{kimiStream(t, "2.7.2", `{"body":"done","declared_relations":[]}`, "sess_prompt")}}
	adapter := New(Config{KimiPath: "/x/kimi", Execer: exec, Timeout: 30 * time.Second})
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-prompt", Adapter: "kimi"})
	defer sess.Close()
	deadline := time.Now().Add(600 * time.Second).Truncate(time.Second)
	h, err := sess.Run(context.Background(), agent.Task{
		TaskID: "t-prompt", Kind: agent.KindGenerate,
		Deadline: deadline, BudgetSource: agent.BudgetSourceRoomSetting,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Result(); err != nil {
		t.Fatal(err)
	}
	prompt := exec.calls[0].stdin
	if !strings.Contains(prompt, deadline.UTC().Format(time.RFC3339)) || !strings.Contains(prompt, agent.BudgetSourceRoomSetting) {
		t.Fatalf("提示词须含实际绝对期限和来源: %q", prompt)
	}
	if strings.Contains(prompt, "about 2 minutes") {
		t.Fatalf("明确期限时不得使用旧提示: %q", prompt)
	}
}
