package agent

import "testing"

func TestEvaluationOverrides(t *testing.T) {
	for _, tc := range []struct {
		kind       TaskKind
		evaluation bool
	}{
		{kind: KindObserve, evaluation: true},
		{kind: KindEvaluateIntent, evaluation: true},
		{kind: KindEvaluateClosure, evaluation: true},
		{kind: KindReviewMemory, evaluation: true},
		{kind: KindGenerate, evaluation: false},
		{kind: KindSummarize, evaluation: false},
		{kind: KindReplyOrPass, evaluation: false},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			if got := IsEvaluationTask(tc.kind); got != tc.evaluation {
				t.Fatalf("IsEvaluationTask = %v，期望 %v", got, tc.evaluation)
			}
			wantModel, wantEffort := "main-model", "main-effort"
			if tc.evaluation {
				wantModel, wantEffort = "eval-model", "eval-effort"
			}
			if got := ModelForTask(tc.kind, "main-model", "eval-model"); got != wantModel {
				t.Fatalf("ModelForTask = %q，期望 %q", got, wantModel)
			}
			if got := ReasoningEffortForTask(tc.kind, "main-effort", "eval-effort"); got != wantEffort {
				t.Fatalf("ReasoningEffortForTask = %q，期望 %q", got, wantEffort)
			}
		})
	}
}

func TestEvaluationOverridesFallBackToPrimary(t *testing.T) {
	for _, kind := range []TaskKind{KindObserve, KindEvaluateIntent, KindEvaluateClosure, KindReviewMemory} {
		if got := ModelForTask(kind, "main-model", ""); got != "main-model" {
			t.Fatalf("%s 空评估模型应回退主模型：%q", kind, got)
		}
		if got := ReasoningEffortForTask(kind, "main-effort", ""); got != "main-effort" {
			t.Fatalf("%s 空评估强度应回退主强度：%q", kind, got)
		}
	}
}
