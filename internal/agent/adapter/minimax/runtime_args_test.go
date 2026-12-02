// 运行参数 argv 契约：模型与 --effort 共用任务分类；内部评估任务优先
// EvalModel/EvalReasoningEffort，公开产出任务使用主配置（mcode 0.7.9 原生强度面）。
package minimax

import (
	"context"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

func TestRuntimeModelArgsMinimax(t *testing.T) {
	out := `{"type":"message","role":"assistant","content":"{\"action\":\"silent\"}"}` + "\n" +
		`{"type":"exec.completed","result":{"status":"succeeded"}}` + "\n"
	exec := &fakeExecer{outputs: []string{out, out, out}}
	adapter := New(Config{McodePath: "/bin/mcode", Execer: exec, Timeout: 30 * time.Second,
		Model: "minimax/MiniMax-M2", EvalModel: "minimax/mini"})
	session, _ := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "minimax"})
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
	if !hasArg(exec.calls[0].argv, "minimax/mini") || hasArg(exec.calls[0].argv, "minimax/MiniMax-M2") {
		t.Fatalf("评估应 EvalModel 优先: %v", exec.calls[0].argv)
	}
	if !hasArg(exec.calls[1].argv, "minimax/MiniMax-M2") || hasArg(exec.calls[1].argv, "minimax/mini") {
		t.Fatalf("生成应用主模型: %v", exec.calls[1].argv)
	}
	// 无覆盖：不注入
	exec2 := &fakeExecer{outputs: []string{out, out}}
	adapter2 := New(Config{McodePath: "/bin/mcode", Execer: exec2, Timeout: 30 * time.Second})
	session2, _ := adapter2.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "minimax"})
	defer session2.Close()
	h, _ := session2.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindGenerate})
	_, _ = h.Result()
	if hasArg(exec2.calls[0].argv, "--model") {
		t.Fatalf("无覆盖不得注入 --model: %v", exec2.calls[0].argv)
	}
}

func TestRuntimeEvaluationOverridesAllKindsMinimax(t *testing.T) {
	s := &session{adapter: New(Config{
		Model: "minimax/main", EvalModel: "minimax/eval",
		ReasoningEffort: "high", EvalReasoningEffort: "low",
	})}
	for _, tc := range []struct {
		kind          agent.TaskKind
		model, effort string
	}{
		{kind: agent.KindEvaluateClosure, model: "minimax/eval", effort: "low"},
		{kind: agent.KindReviewMemory, model: "minimax/eval", effort: "low"},
		{kind: agent.KindGenerate, model: "minimax/main", effort: "high"},
		{kind: agent.KindSummarize, model: "minimax/main", effort: "high"},
		{kind: agent.KindReplyOrPass, model: "minimax/main", effort: "high"},
	} {
		argv := s.runtimeArgs(agent.Task{Kind: tc.kind})
		if !hasArg(argv, tc.model) || !hasArg(argv, tc.effort) {
			t.Fatalf("%s 应使用模型 %s、强度 %s：%v", tc.kind, tc.model, tc.effort, argv)
		}
	}
}
