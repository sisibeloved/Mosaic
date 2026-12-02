package kimi

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

type scriptedStreamingExecer struct {
	release  chan struct{}
	code     int
	earlyEOF bool
}

func (e *scriptedStreamingExecer) Exec(context.Context, []string, []string, string, string) (string, int, error) {
	return "", -1, errors.New("legacy Exec 不应被流式路径调用")
}

func (e *scriptedStreamingExecer) ExecStreaming(ctx context.Context, _ []string, _ []string, _ string, _ string, emit func(StreamOutput)) (ProcessResult, error) {
	stdout := `{"role":"assistant","content":"{\"body\":\"stdout-ok\",\"declared_relations\":[]}"}` + "\n"
	emit(StreamOutput{Stream: "stdout", Line: strings.TrimSuffix(stdout, "\n")})
	emit(StreamOutput{Stream: "stderr", Line: `{"role":"assistant","content":"{\"body\":\"stderr-leak\"}"}`})
	if e.earlyEOF {
		emit(StreamOutput{Stream: "stdout", EOF: true})
		emit(StreamOutput{Stream: "stderr", Line: "error: stdout closed"})
		return ProcessResult{Stdout: stdout, Stderr: "error: stdout closed\n", ExitCode: 9}, nil
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return ProcessResult{}, ctx.Err()
	}
	return ProcessResult{Stdout: stdout, ExitCode: e.code}, nil
}

func runStreamingAdapter(t *testing.T, exec *scriptedStreamingExecer) (agent.Handle, <-chan agent.ExecutionEvent) {
	t.Helper()
	adapter := New(Config{KimiPath: "/x/kimi", Execer: exec, Timeout: 2 * time.Second})
	sess, err := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-stream", Adapter: "kimi"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	h, err := sess.Run(context.Background(), agent.Task{TaskID: "t-stream", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatal(err)
	}
	events, ok := h.(interface {
		ExecutionEvents() <-chan agent.ExecutionEvent
	})
	if !ok {
		t.Fatal("Kimi 句柄未暴露内部执行事件")
	}
	return h, events.ExecutionEvents()
}

func TestKimiEventsArriveBeforeProcessExitWithoutPublicDraftLeak(t *testing.T) {
	exec := &scriptedStreamingExecer{release: make(chan struct{})}
	h, events := runStreamingAdapter(t, exec)
	resultDone := make(chan agent.Result, 1)
	go func() {
		res, _ := h.Result()
		resultDone <- res
	}()
	select {
	case ev := <-events:
		if ev.Kind != agent.ExecutionActivity || ev.AttemptID != "t-stream" || ev.Sequence == 0 {
			t.Fatalf("首个可识别事件应在退出前到达且身份完整: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("进程仍运行时未收到逐行事件")
	}
	select {
	case res := <-resultDone:
		t.Fatalf("事件到达不得冒充进程已退出: %+v", res)
	default:
	}
	if update, ok := <-h.Updates(); ok || strings.Contains(update.Text, "stdout-ok") {
		t.Fatalf("内部协议事件不得泄漏到公共草稿: %+v open=%v", update, ok)
	}
	close(exec.release)
	res := <-resultDone
	if got := res.Data["body"]; got != "stdout-ok" {
		t.Fatalf("stderr 的 JSON 不得混入 stdout 协议结果: body=%v", got)
	}
}

func TestKimiEarlyStdoutEOFThenFailureIsAuthoritative(t *testing.T) {
	h, events := runStreamingAdapter(t, &scriptedStreamingExecer{earlyEOF: true})
	degraded := false
	for ev := range events {
		if ev.Kind == agent.ExecutionObservation && ev.Name == "stdout_eof" {
			degraded = true
		}
	}
	_, err := h.Result()
	if err == nil || !strings.Contains(err.Error(), "stdout closed") || !strings.Contains(err.Error(), "退出码 9") {
		t.Fatalf("提前关流后的非零退出必须成为权威失败并保留 stderr: %v", err)
	}
	if !degraded {
		t.Fatal("提前 EOF 必须标记观测降级")
	}
}

func TestKimiLegacyExecerMarksFinalOnlyObservation(t *testing.T) {
	exec := &fakeExecer{outputs: []string{kimiStream(t, "2.7.2", `{"body":"ok","declared_relations":[]}`, "sess_legacy")}}
	adapter := newTestAdapter(exec)
	sess, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p-legacy", Adapter: "kimi"})
	h, _ := sess.Run(context.Background(), agent.Task{TaskID: "t-legacy", Kind: agent.KindGenerate})
	if _, err := h.Result(); err != nil {
		t.Fatal(err)
	}
	events := h.(interface {
		ExecutionEvents() <-chan agent.ExecutionEvent
	}).ExecutionEvents()
	found := false
	for ev := range events {
		if ev.Kind == agent.ExecutionObservation && ev.Name == "final_only" {
			found = true
		}
	}
	if !found {
		t.Fatal("仅有终态的 Execer 必须显式降级，不得伪装实时活动")
	}
}

func TestProcessExecerStreamingNativeAndWSL(t *testing.T) {
	for _, runtime := range []string{"native", "wsl"} {
		t.Run(runtime, func(t *testing.T) {
			var execer StreamingExecer
			if runtime == "native" {
				execer = &processExecer{}
			} else {
				execer = &wslExecer{distro: "test", commandContext: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
					return exec.CommandContext(ctx, os.Args[0], "-test.run=TestKimiStreamingHelper", "--", "slow")
				}}
			}
			argv := []string{os.Args[0], "-test.run=TestKimiStreamingHelper", "--", "slow"}
			if runtime == "wsl" {
				argv = nil
			}
			env := append(os.Environ(), "GO_WANT_KIMI_STREAM_HELPER=1")
			var mu sync.Mutex
			var lines []StreamOutput
			first := make(chan struct{})
			var once sync.Once
			done := make(chan struct{})
			go func() {
				select {
				case <-first:
					select {
					case <-done:
						t.Error("首行到达前进程已退出")
					default:
					}
				case <-time.After(2 * time.Second):
					t.Error("未在退出前逐行读到 stdout")
				}
			}()
			result, err := execer.ExecStreaming(context.Background(), argv, env, "", "", func(out StreamOutput) {
				mu.Lock()
				lines = append(lines, out)
				mu.Unlock()
				if out.Stream == "stdout" && out.Line != "" {
					once.Do(func() { close(first) })
				}
			})
			close(done)
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("流式执行失败: result=%+v err=%v", result, err)
			}
			if strings.Contains(result.Stdout, "diagnostic") || !strings.Contains(result.Stderr, "diagnostic") {
				t.Fatalf("stdout/stderr 必须分离: %+v", result)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(lines) < 2 {
				t.Fatalf("应分别观察到 stdout/stderr 行: %+v", lines)
			}
		})
	}
}

func TestKimiStreamingHelper(t *testing.T) {
	if os.Getenv("GO_WANT_KIMI_STREAM_HELPER") != "1" {
		return
	}
	args := os.Args
	mode := args[len(args)-1]
	if mode == "early-close" {
		_, _ = os.Stdout.WriteString("{\"role\":\"assistant\",\"content\":\"partial\"}\n")
		_ = os.Stdout.Close()
		_, _ = os.Stderr.WriteString("error: helper closed stdout\n")
		time.Sleep(50 * time.Millisecond)
		os.Exit(9)
	}
	_, _ = os.Stdout.WriteString("{\"role\":\"assistant\",\"content\":\"first\"}\n")
	_, _ = os.Stderr.WriteString("diagnostic: separate\n")
	time.Sleep(100 * time.Millisecond)
	_, _ = os.Stdout.WriteString("{\"role\":\"meta\",\"type\":\"session.resume_hint\",\"session_id\":\"session_helper\"}\n")
	os.Exit(0)
}

func TestProcessExecerEarlyStdoutCloseThenFailure(t *testing.T) {
	execer := &processExecer{}
	env := append(os.Environ(), "GO_WANT_KIMI_STREAM_HELPER=1")
	eof := false
	result, err := execer.ExecStreaming(context.Background(), []string{os.Args[0], "-test.run=TestKimiStreamingHelper", "--", "early-close"}, env, "", "", func(out StreamOutput) {
		if out.Stream == "stdout" && out.EOF {
			eof = true
		}
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if result.ExitCode != 9 || !eof || !strings.Contains(result.Stderr, "closed stdout") {
		t.Fatalf("提前关 stdout 后失败须保留 exit/stderr/EOF: result=%+v eof=%v err=%v", result, eof, err)
	}
}
