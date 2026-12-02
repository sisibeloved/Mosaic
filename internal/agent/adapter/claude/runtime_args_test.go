package claude

import (
	"testing"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

func TestRuntimeEvaluationOverridesAllKindsClaude(t *testing.T) {
	s := &session{adapter: New(Config{
		Model: "main-model", EvalModel: "eval-model",
		ReasoningEffort: "high", EvalReasoningEffort: "low",
	})}
	for _, tc := range []struct {
		kind          agent.TaskKind
		model, effort string
	}{
		{kind: agent.KindEvaluateClosure, model: "eval-model", effort: "low"},
		{kind: agent.KindReviewMemory, model: "eval-model", effort: "low"},
		{kind: agent.KindGenerate, model: "main-model", effort: "high"},
		{kind: agent.KindSummarize, model: "main-model", effort: "high"},
		{kind: agent.KindReplyOrPass, model: "main-model", effort: "high"},
	} {
		argv := s.runtimeArgs(agent.Task{Kind: tc.kind})
		if !containsPair(argv, "--model", tc.model) || !containsPair(argv, "--effort", tc.effort) {
			t.Fatalf("%s 应使用模型 %s、强度 %s：%v", tc.kind, tc.model, tc.effort, argv)
		}
	}
}
