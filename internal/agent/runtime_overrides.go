package agent

// IsEvaluationTask 报告任务是否只产出内部评估/策展结果。公开发言、摘要和
// 单次回应使用主模型与主推理强度，不因低延迟评估覆盖而降低表达质量。
func IsEvaluationTask(kind TaskKind) bool {
	switch kind {
	case KindObserve, KindEvaluateIntent, KindEvaluateClosure, KindReviewMemory:
		return true
	default:
		return false
	}
}

// ModelForTask 解析任务模型覆盖：评估专用模型优先，空值回退主模型。
func ModelForTask(kind TaskKind, model, evalModel string) string {
	if IsEvaluationTask(kind) && evalModel != "" {
		return evalModel
	}
	return model
}

// ReasoningEffortForTask 解析任务推理强度：评估专用强度优先，空值回退主强度。
func ReasoningEffortForTask(kind TaskKind, effort, evalEffort string) string {
	if IsEvaluationTask(kind) && evalEffort != "" {
		return evalEffort
	}
	return effort
}
