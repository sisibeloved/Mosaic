// UT 层：native-codex 适配器（切片 E 本体）——
// 事件流解析（真实 fixtures）、JSON 提取、任务→提示词→结果映射、
// 会话 resume 连续性、取消语义、PATH 注入。
// TDD：本文件先行于实现（红→绿）。fixtures 为 2026-08-28 真机 codex 0.149.1 捕获。
package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("fixtures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return raw
}

// ---- 解析器 ----

func TestParseSimpleStream(t *testing.T) {
	parsed, err := ParseStream(loadFixture(t, "exec-simple.jsonl"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.ThreadID != "01a04b2c-4142-78b3-8954-67b581ebd0eb" {
		t.Fatalf("thread id = %s", parsed.ThreadID)
	}
	if len(parsed.Messages) != 1 || parsed.Messages[0] != "pong" {
		t.Fatalf("messages = %v", parsed.Messages)
	}
	if parsed.Usage == nil || parsed.Usage.InputTokens != 21290 || parsed.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", parsed.Usage)
	}
	if parsed.Err != "" {
		t.Fatalf("不应有错误：%s", parsed.Err)
	}
}

func TestParseIntentStream(t *testing.T) {
	parsed, err := ParseStream(loadFixture(t, "exec-intent.jsonl"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	data, err := ExtractJSON(parsed.Messages[0])
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	for _, field := range []string{"action", "type", "public_rationale", "scores"} {
		if _, ok := data[field]; !ok {
			t.Fatalf("turn_intent 缺字段 %q", field)
		}
	}
	if parsed.Usage == nil || parsed.Usage.OutputTokens != 113 {
		t.Fatalf("usage = %+v", parsed.Usage)
	}
}

func TestParseErrorStream(t *testing.T) {
	parsed, err := ParseStream(loadFixture(t, "exec-error.jsonl"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Err == "" {
		t.Fatal("错误流必须置 Err")
	}
	if !strings.Contains(parsed.Err, "invalid_request_error") {
		t.Fatalf("Err 应保留上游信息：%s", parsed.Err)
	}
}

func TestParseIgnoresNonJSONLines(t *testing.T) {
	stream := "noise line\n" + `{"type":"thread.started","thread_id":"t1"}` + "\nwarn: something\n"
	parsed, err := ParseStream([]byte(stream))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.ThreadID != "t1" {
		t.Fatalf("thread = %s", parsed.ThreadID)
	}
}

// ---- JSON 提取 ----

func TestExtractJSONVariants(t *testing.T) {
	cases := map[string]string{
		"裸 JSON": `{"a":1}`,
		"围栏":     "```json\n{\"a\":1}\n```",
		"前后有散文":  `Here you go: {"a":1} hope it helps`,
		"嵌套":     `{"scores":{"relevance":0.5},"action":"speak"}`,
	}
	for name, text := range cases {
		data, err := ExtractJSON(text)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := data["a"].(float64); !ok {
			if _, ok2 := data["action"]; !ok2 {
				t.Fatalf("%s: 提取结果不符 %v", name, data)
			}
		}
	}
	if _, err := ExtractJSON("no json here at all"); err == nil {
		t.Fatal("无 JSON 必须报错")
	}
}

// WSL 运行面（M1 收口补课）：wsl.exe 参数构造与发行版内 HOME 环境。
func TestWSLArgsConstruction(t *testing.T) {
	got := wslArgs("Ubuntu-22.04", []string{"HOME=/home/u", "PATH=/x"}, []string{"/home/u/.nvm/versions/node/v22/bin/codex", "exec", "-"})
	// 复审 #7：env -i——发行版默认环境（profile 注入/WSLENV 透传）不在白名单内
	// --exec（2026-09-01 实证）：`--` 剩余参数经发行版默认 shell 解释，元字符必毁；
	// 直 exec 消除隐患（stdin 提示词照常流动）。
	want := []string{
		"-d", "Ubuntu-22.04", "--exec", "env", "-i",
		"HOME=/home/u", "PATH=/x",
		"/home/u/.nvm/versions/node/v22/bin/codex", "exec", "-",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("wslArgs = %v（期望 %v）", got, want)
	}
}

func TestWSLEnvUsesDistroHome(t *testing.T) {
	env := codexEnvWithHome("/home/u/bin/codex", "/home/u")
	joined := strings.Join(env, "\x00")
	for _, want := range []string{"HOME=/home/u\x00", "CODEX_HOME=/home/u/.codex", "PATH=/home/u/bin:"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("env 缺 %q：%v", want, env)
		}
	}
}

// ---- Execer 捕获装置 ----

type capturedCall struct {
	argv  []string
	env   []string
	stdin string
}

type fakeExecer struct {
	mu    sync.Mutex
	calls []capturedCall
	// 按调用序返回预置输出
	outputs []string // 每次调用的 JSONL stdout
}

func (f *fakeExecer) Exec(ctx context.Context, argv []string, env []string, stdin string) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := len(f.calls)
	f.calls = append(f.calls, capturedCall{argv: append([]string(nil), argv...), env: env, stdin: stdin})
	if idx < len(f.outputs) {
		return f.outputs[idx], 0, nil
	}
	return "", 0, nil
}

func newTestAdapter(exec Execer) *Adapter {
	return New(Config{CodexPath: "/nvm/bin/codex", Execer: exec, Timeout: 30 * time.Second})
}

// WorkDir 隔离下的 argv 形态（回归：resume 传 -C 会被 codex 拒绝 exit 2，
// 实证 2026-08-28——生产 ST 抓到，此处钉住 argv 契约）。
func TestWorkDirResumeArgvShape(t *testing.T) {
	first := `{"type":"thread.started","thread_id":"thr_1"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"action\":\"silent\"}"}}` + "\n" +
		`{"type":"turn.completed"}`
	second := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"body\":\"d\"}"}}` + "\n" +
		`{"type":"turn.completed"}`
	exec := &fakeExecer{outputs: []string{first, second}}
	adapter := New(Config{CodexPath: "/nvm/bin/codex", Execer: exec, Timeout: 30 * time.Second, WorkDir: "/tmp/agent-work"})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h1, _ := session.Run(context.Background(), agent.Task{TaskID: "t1", Kind: agent.KindEvaluateIntent})
	_, _ = h1.Result()
	h2, _ := session.Run(context.Background(), agent.Task{TaskID: "t2", Kind: agent.KindGenerate})
	_, _ = h2.Result()

	if got := exec.calls[0].argv; !contains(got, "-C") {
		t.Fatalf("首轮 exec 应带 -C 工作目录：%v", got)
	}
	resumeArgv := exec.calls[1].argv
	if contains(resumeArgv, "-C") {
		t.Fatalf("resume 子命令不接受 -C（实证 exit 2）：%v", resumeArgv)
	}
	if resumeArgv[2] != "resume" || !contains(resumeArgv, "thr_1") || !contains(resumeArgv, "-") {
		t.Fatalf("resume argv 形态不符：%v", resumeArgv)
	}
}

func TestSessionRunUsesExecThenResume(t *testing.T) {
	first := `{"type":"thread.started","thread_id":"thr_1"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"action\":\"silent\"}"}}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":2}}`
	second := `{"type":"thread.started","thread_id":"thr_1"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"body\":\"draft\"}"}}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":20,"output_tokens":3}}`
	exec := &fakeExecer{outputs: []string{first, second}}
	adapter := newTestAdapter(exec)

	ctx := context.Background()
	session, err := adapter.Boot(ctx, agent.Profile{ProfileID: "p1", Adapter: "codex"})
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	defer session.Close()

	// 第一次：codex exec（无 resume）
	intentTask := agent.Task{TaskID: "t1", Kind: agent.KindEvaluateIntent, ParticipantID: "par_c", RoomID: "r"}
	h1, err := session.Run(ctx, intentTask)
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	res1, err := h1.Result()
	if err != nil {
		t.Fatalf("result1: %v", err)
	}
	if res1.Block != "turn_intent" || res1.Data["action"] != "silent" {
		t.Fatalf("intent 映射不符：%+v", res1)
	}
	if res1.Usage == nil || res1.Usage.InputTokens != 10 {
		t.Fatalf("usage 丢失：%+v", res1.Usage)
	}
	if got := exec.calls[0].argv; got[0] != "/nvm/bin/codex" || got[1] != "exec" || contains(got, "resume") {
		t.Fatalf("首次应 exec 不 resume：%v", got[:3])
	}
	// PATH 注入：可执行目录前置（nvm 布局教训）
	if !envHasPATHPrefix(exec.calls[0].env, "/nvm/bin") {
		t.Fatalf("env PATH 未前置可执行目录：%v", exec.calls[0].env)
	}

	// 第二次：resume thr_1（会话连续性，RFC-0002 逻辑会话）
	genTask := agent.Task{TaskID: "t2", Kind: agent.KindGenerate, ParticipantID: "par_c", RoomID: "r"}
	h2, err := session.Run(ctx, genTask)
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	res2, err := h2.Result()
	if err != nil {
		t.Fatalf("result2: %v", err)
	}
	if res2.Block != "public_draft" {
		t.Fatalf("generate 映射不符：%+v", res2)
	}
	argv := exec.calls[1].argv
	if argv[1] != "exec" || argv[2] != "resume" || !contains(argv, "thr_1") {
		t.Fatalf("第二次应 resume thr_1：%v", argv[:4])
	}
}

func TestGeneratePlainFallback(t *testing.T) {
	stream := `{"type":"thread.started","thread_id":"thr_x"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"纯文本回答，不是 JSON"}}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":5}}`
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	res, err := h.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if res.Block != "public_draft" || res.Data["body"] != "纯文本回答，不是 JSON" {
		t.Fatalf("纯文本应回退 body 映射：%+v", res)
	}
}

// agent-native：提示词必须携带任务身份（grant/receipt/thread），Context Receipt 可证伪。
func TestBuildPromptCarriesTaskIdentity(t *testing.T) {
	grant := &agent.Grant{GrantID: "grant_x", Rank: 1, Epoch: 7}
	prompt, err := buildPrompt(agent.Task{
		TaskID: "tsk_1", Kind: agent.KindGenerate, RoomID: "room_1", ThreadID: "thr_1",
		Grant:   grant,
		Context: agent.Context{Inline: map[string]any{"k": "v"}, ReceiptRef: "rcpt_abc"},
	})
	if err != nil {
		t.Fatalf("buildPrompt: %v", err)
	}
	for _, want := range []string{"grant_x", "rcpt_abc", "thr_1", "Charter"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt 缺身份要素 %q", want)
		}
	}
}

// 二轮审校 #4：发布安全门——控制字符剔除、超限截断（显式标注）、空正文拒发布。
func TestGeneratePublishSanitizeGate(t *testing.T) {
	t.Run("控制字符剔除", func(t *testing.T) {
		stream := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"line\u0000one\u0007\u000b\r\nline\ttwo"}}` + "\n" + `{"type":"turn.completed"}`
		exec := &fakeExecer{outputs: []string{stream}}
		adapter := newTestAdapter(exec)
		session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
		defer session.Close()
		h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
		res, err := h.Result()
		if err != nil {
			t.Fatalf("result: %v", err)
		}
		if body, _ := res.Data["body"].(string); body != "lineone\nline\ttwo" {
			t.Fatalf("控制字符应被剔除：%q", body)
		}
	})
	t.Run("空正文拒绝", func(t *testing.T) {
		stream := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"   \u0000 "}}` + "\n" + `{"type":"turn.completed"}`
		exec := &fakeExecer{outputs: []string{stream}}
		adapter := newTestAdapter(exec)
		session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
		defer session.Close()
		h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
		if _, err := h.Result(); err == nil {
			t.Fatal("空正文必须拒绝发布")
		}
	})
}

// 复审 #6：封闭 DTO——模型输出的附加键不进发布载荷（走私通道封死）；
// declared_relations 非数组按缺省空数组处理。
func TestGenerateClosedDTOProjection(t *testing.T) {
	stream := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"body\":\"答案\",\"declared_relations\":\"oops\",\"hidden_channel\":\"smuggle\"}"}}` + "\n" + `{"type":"turn.completed"}`
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	res, err := h.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if len(res.Data) != 2 {
		t.Fatalf("封闭 DTO 只允许 body+declared_relations，got keys: %v", res.Data)
	}
	if body, _ := res.Data["body"].(string); body != "答案" {
		t.Fatalf("body 投影不符：%q", body)
	}
	if rel, ok := res.Data["declared_relations"].([]any); !ok || len(rel) != 0 {
		t.Fatalf("非数组 declared_relations 应归一为空数组：%T %v", res.Data["declared_relations"], res.Data["declared_relations"])
	}
	if _, exists := res.Data["hidden_channel"]; exists {
		t.Fatal("模型附加键不得进入发布载荷")
	}
}

// 复审 #6：DLP 门——秘密形状（API key/bearer/token）不得进入发布正文。
func TestGeneratePublishRedactsSecrets(t *testing.T) {
	raw := "key sk-abcdefghijklmnopqrst then Bearer abcdef123456789012 and ghp_" + strings.Repeat("a", 30)
	stream := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"` + raw + `"}}` + "\n" + `{"type":"turn.completed"}`
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	res, err := h.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	body, _ := res.Data["body"].(string)
	for _, leak := range []string{"sk-abcdefghijklmnopqrst", "Bearer abcdef", strings.Repeat("a", 30)} {
		if strings.Contains(body, leak) {
			t.Fatalf("秘密形状泄漏进发布正文：%q", body)
		}
	}
	if !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("秘密应替换为 [REDACTED]：%q", body)
	}
}

// 四轮复审 #7：declared_relations 过正文同款安全门——非字符串项丢弃、
// DLP 秘密剔除、空项丢弃、至多 8 项。
func TestGenerateRelationsGate(t *testing.T) {
	stream := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"body\":\"ok\",\"declared_relations\":[\"ref-1\",42,\"key sk-abcdefghijklmnopqrst\",{\"smuggle\":true},\"   \",\"r3\", \"r4\", \"r5\", \"r6\", \"r7\", \"r8\", \"r9\", \"r10\", \"r11\"]}"}}` + "\n" + `{"type":"turn.completed"}`
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	res, err := h.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	rels, ok := res.Data["declared_relations"].([]any)
	if !ok {
		t.Fatalf("relations 应为数组：%T", res.Data["declared_relations"])
	}
	if len(rels) != 8 {
		t.Fatalf("应保留 ref-1 + [REDACTED] + r3..r8 共 8 项，got %d: %v", len(rels), rels)
	}
	if rels[0] != "ref-1" {
		t.Fatalf("首项应保留：%v", rels[0])
	}
	if !strings.Contains(rels[1].(string), "[REDACTED]") || strings.Contains(rels[1].(string), "sk-") {
		t.Fatalf("秘密形状必须被剔除：%v", rels[1])
	}
	for _, r := range rels {
		if _, isStr := r.(string); !isStr {
			t.Fatalf("非字符串项不得保留：%v", rels)
		}
	}
}

func TestCancelYieldsStale(t *testing.T) {
	blocking := &blockingExecer{}
	adapter := newTestAdapter(blocking)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	h.Cancel()
	if _, err := h.Result(); err != agent.ErrStale {
		t.Fatalf("取消后应 ErrStale，got %v", err)
	}
}

type blockingExecer struct{}

func (b *blockingExecer) Exec(ctx context.Context, argv, env []string, stdin string) (string, int, error) {
	<-ctx.Done() // 模拟长任务被杀
	return "", -1, ctx.Err()
}

type deadlineExitExecer struct{}

func (b *deadlineExitExecer) Exec(ctx context.Context, argv, env []string, stdin string) (string, int, error) {
	<-ctx.Done()
	return "", -1, nil // 生产 processExecer：被杀的进程以 ExitError/退出码返回，err=nil
}

func TestTaskDeadlineReportsTimeout(t *testing.T) {
	adapter := New(Config{CodexPath: "/bin/codex", Execer: &deadlineExitExecer{}, Timeout: 20 * time.Millisecond})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent})
	_, err := h.Result()
	if err == nil || !strings.Contains(err.Error(), "任务超时") || strings.Contains(err.Error(), "无 agent_message") {
		t.Fatalf("期限耗尽应明确报超时，不得误报空输出：%v", err)
	}
}

func TestTaskDeadlineParentCancelYieldsStale(t *testing.T) {
	adapter := New(Config{CodexPath: "/bin/codex", Execer: &deadlineExitExecer{}, Timeout: time.Second})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	ctx, cancel := context.WithCancel(context.Background())
	h, _ := session.Run(ctx, agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent})
	cancel()
	if _, err := h.Result(); err != agent.ErrStale {
		t.Fatalf("父上下文取消应保持 ErrStale：%v", err)
	}
}

type staticExitExecer struct {
	stdout string
	code   int
}

func (e *staticExitExecer) Exec(context.Context, []string, []string, string) (string, int, error) {
	return e.stdout, e.code, nil
}

func TestNonzeroExitDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, stdout, want string
		code               int
	}{
		{name: "流内富错误优先", stdout: `{"type":"turn.failed","error":{"message":"upstream broken"}}`, code: 4, want: "upstream broken"},
		{name: "无富错误报退出码", stdout: `{"type":"thread.started","thread_id":"thr_1"}`, code: 4, want: "退出码 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := New(Config{CodexPath: "/bin/codex", Execer: &staticExitExecer{stdout: tc.stdout, code: tc.code}, Timeout: time.Second})
			session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
			defer session.Close()
			h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent})
			_, err := h.Result()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误应包含 %q：%v", tc.want, err)
			}
		})
	}
}

func TestNonzeroExitSuccessWithoutMessageKeepsDiagnostic(t *testing.T) {
	adapter := New(Config{CodexPath: "/bin/codex", Execer: &staticExitExecer{}, Timeout: time.Second})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, _ := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent})
	_, err := h.Result()
	if err == nil || !strings.Contains(err.Error(), "无 agent_message 输出") {
		t.Fatalf("正常退出但无消息应保留原诊断：%v", err)
	}
}

func TestUnknownKindRejected(t *testing.T) {
	adapter := newTestAdapter(&fakeExecer{})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	if _, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindObserve}); err == nil {
		t.Fatal("codex 不支持 observe（Capabilities.Observe=false），必须拒绝")
	}
}

func TestErrorStreamSurfacesFailure(t *testing.T) {
	exec := &fakeExecer{outputs: []string{string(loadFixture(t, "exec-error.jsonl"))}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := h.Result(); err == nil {
		t.Fatal("错误流必须导致任务失败（不虚构结果）")
	}
}

func TestPromptContainsStimulusAndSchemaInstruction(t *testing.T) {
	exec := &fakeExecer{outputs: []string{
		`{"type":"thread.started","thread_id":"t"}` + "\n" +
			`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"action\":\"silent\"}"}}` + "\n" +
			`{"type":"turn.completed","usage":{}}`,
	}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	stimulus := map[string]any{"body": "讨论刺激：选 SQLite 还是 PG"}
	task := agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent, Context: agent.Context{Inline: stimulus}}
	h, err := session.Run(context.Background(), task)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := h.Result(); err != nil {
		t.Fatalf("result: %v", err)
	}
	// 提示词经 stdin（避免 argv 转义问题），含刺激内容与 JSON 指令
	stdin := exec.calls[0].stdin
	if !strings.Contains(stdin, "选 SQLite 还是 PG") {
		t.Fatalf("提示词缺刺激内容：%q", stdin)
	}
	if !strings.Contains(stdin, "JSON") {
		t.Fatalf("提示词缺 JSON 输出指令：%q", stdin)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func envHasPATHPrefix(env []string, dir string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") && strings.HasPrefix(strings.TrimPrefix(kv, "PATH="), dir) {
			return true
		}
	}
	return false
}

var _ = json.Marshal

// 评估降档（dogfood 性能治理）：评估任务 argv 带 -m <EvalModel>（首轮与 resume 均带），
// 生成任务不带。
func TestEvalModelArgsOnlyForEval(t *testing.T) {
	msg := `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"action\":\"silent\"}"}}` + "\n" +
		`{"type":"turn.completed"}`
	first := `{"type":"thread.started","thread_id":"thr_1"}` + "\n" + msg
	exec := &fakeExecer{outputs: []string{first, msg, msg}}
	adapter := New(Config{CodexPath: "/nvm/bin/codex", Execer: exec, Timeout: 30 * time.Second, EvalModel: "mini-x"})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	run := func(kind agent.TaskKind) {
		h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: kind})
		if err != nil {
			t.Fatalf("run %s: %v", kind, err)
		}
		_, _ = h.Result()
	}
	run(agent.KindEvaluateIntent) // 首轮 exec
	run(agent.KindEvaluateIntent) // resume
	run(agent.KindGenerate)       // resume
	for i, want := range []bool{true, true, false} {
		got := contains(exec.calls[i].argv, "-m") && contains(exec.calls[i].argv, "mini-x")
		if got != want {
			t.Fatalf("calls[%d] 评估降档标记 = %v, want %v：%v", i, got, want, exec.calls[i].argv)
		}
	}
}

// v1.69（2026-09-08 狗粮实证事故链，首发于 minimax）：generate 位回决策 JSON
// （无 body）曾被散文回退原样发布进房间正文——现在拒绝发布，不冒充发言。
func TestGenerateRejectsDecisionJSON(t *testing.T) {
	stream := `{"type":"thread.started","thread_id":"thr_x"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"action\":\"silent\",\"public_rationale\":\"已交付\"}"}}` + "\n" +
		`{"type":"turn.completed"}`
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, rerr := h.Result(); rerr == nil {
		t.Fatal("决策 JSON 误入 generate 位必须失败，不得发布")
	} else if !strings.Contains(rerr.Error(), "缺可用 body") {
		t.Fatalf("错误应指明缺可用 body：%v", rerr)
	}
}

// 评估/生成指令必须隔离元任务与房间任务（措辞与 kimi/minimax 同源——三适配器
// 狗粮口径一致）。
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

// v1.70：记忆评审映射 + generate 位 history_query 两段式出口（与 kimi/minimax 同口径）。
func TestMemoryReviewAndHistoryQuery(t *testing.T) {
	stream := `{"type":"thread.started","thread_id":"thr_x"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"ops\":[{\"action\":\"add\",\"content\":\"用户偏好简短回复\"}],\"public_rationale\":\"沉淀\"}"}}` + "\n" +
		`{"type":"turn.completed"}`
	exec := &fakeExecer{outputs: []string{stream}}
	adapter := newTestAdapter(exec)
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	defer session.Close()
	h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindReviewMemory})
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

	qstream := `{"type":"thread.started","thread_id":"thr_y"}` + "\n" +
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"history_query\":\"早期结论\"}"}}` + "\n" +
		`{"type":"turn.completed"}`
	exec2 := &fakeExecer{outputs: []string{qstream}}
	session2, _ := newTestAdapter(exec2).Boot(context.Background(), agent.Profile{ProfileID: "p2", Adapter: "codex"})
	defer session2.Close()
	h2, _ := session2.Run(context.Background(), agent.Task{TaskID: "t2", Kind: agent.KindGenerate})
	res2, err2 := h2.Result()
	if err2 != nil {
		t.Fatalf("history_query 不是错误: %v", err2)
	}
	if res2.Block != agent.BlockHistoryRequest || res2.Data["history_query"] != "早期结论" {
		t.Fatalf("history_request 块不符: %+v", res2)
	}
}
