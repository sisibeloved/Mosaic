package agent

import (
	"fmt"
	"testing"
	"time"
)

func watchdogFixture() (*Watchdog, time.Time) {
	start := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	task := Task{TaskID: "task", RoomID: "run", AttemptID: "attempt", Deadline: start.Add(600 * time.Second)}
	return NewWatchdog(task, DefaultWatchdogPolicy(), start), start
}

func watchdogEvent(at time.Time, kind ExecutionEventKind, name, call, tool, fingerprint string) ExecutionEvent {
	return ExecutionEvent{
		RunID: "run", AttemptID: "attempt", CallID: call, ToolCallID: tool,
		Kind: kind, Name: name, Fingerprint: fingerprint, PhaseEvidence: true, ObservedAt: at,
	}
}

func advanceToRFC280(t *testing.T, w *Watchdog, start time.Time) {
	t.Helper()
	w.Observe(watchdogEvent(start, ExecutionStage, "model_call", "1", "", "call-1"))
	w.Observe(watchdogEvent(start.Add(90*time.Second), ExecutionActivity, "assistant", "1", "", "delta-90"))
	w.Observe(watchdogEvent(start.Add(110*time.Second), ExecutionProgress, "tool_started", "1", "tool-a", "tool-start"))
	if got := w.Check(start.Add(180 * time.Second)).State; got != ExecutionDelayed {
		t.Fatalf("180s 软目标应只标记延迟，实际 %s", got)
	}
	w.Observe(watchdogEvent(start.Add(250*time.Second), ExecutionProgress, "tool_finished", "1", "tool-a", "tool-finish"))
	w.Observe(watchdogEvent(start.Add(250*time.Second), ExecutionStage, "model_call", "2", "", "call-2"))
	w.Observe(watchdogEvent(start.Add(280*time.Second), ExecutionActivity, "assistant", "2", "", "delta-280"))
}

func TestWatchdogRFC32Successful300Seconds(t *testing.T) {
	w, start := watchdogFixture()
	w.Observe(watchdogEvent(start, ExecutionStage, "model_call", "1", "", "call-1"))
	if got := w.NextCheck(); !got.Equal(start.Add(150 * time.Second)) {
		t.Fatalf("首响应检查 = %v", got)
	}
	advanceToRFC280(t, w, start)
	if got := w.NextCheck(); !got.Equal(start.Add(320 * time.Second)) {
		t.Fatalf("280s 有效增量后的检查 = %v, want 320s", got)
	}
	if got := w.Snapshot(start.Add(280 * time.Second)); got.SoftRevisions != 1 || got.SoftTarget.After(w.hardDeadline) {
		t.Fatalf("可信工具进展应恰修订一次软目标且不越硬期限: %+v", got)
	}
	if !w.Complete(start.Add(300 * time.Second)) {
		t.Fatal("300s 权威结果应成功")
	}
	if got := w.Snapshot(start.Add(300 * time.Second)); got.State != ExecutionCompleted {
		t.Fatalf("完成状态 = %+v", got)
	}
}

func TestWatchdogRFC32Silence320SingleGraceAndActivityRecovery(t *testing.T) {
	w, start := watchdogFixture()
	advanceToRFC280(t, w, start)
	if got := w.Check(start.Add(319 * time.Second)).State; got == ExecutionSuspectedStalled {
		t.Fatal("窗口尚未到期不得误判")
	}
	got := w.Check(start.Add(320 * time.Second))
	if got.State != ExecutionSuspectedStalled || !got.GraceUntil.Equal(start.Add(340*time.Second)) {
		t.Fatalf("320s 应进入疑似停滞并给单次宽限: %+v", got)
	}
	w.Observe(watchdogEvent(start.Add(325*time.Second), ExecutionActivity, "assistant", "2", "", "delta-325"))
	got = w.Snapshot(start.Add(325 * time.Second))
	if got.State != ExecutionRunning || !got.LastActivityAt.Equal(start.Add(325*time.Second)) {
		t.Fatalf("宽限内有效活动应恢复执行（软目标已随工具进展修订）: %+v", got)
	}
	if got := w.Check(start.Add(340 * time.Second)); got.State == ExecutionCancelPending {
		t.Fatal("恢复后不得消费旧宽限并取消")
	}
}

func TestWatchdogHeartbeatReplayAndSingleGraceCannotExtend(t *testing.T) {
	w, start := watchdogFixture()
	advanceToRFC280(t, w, start)
	w.Check(start.Add(320 * time.Second))
	w.Observe(watchdogEvent(start.Add(325*time.Second), ExecutionHeartbeat, "running", "2", "", "heartbeat-new"))
	replay := watchdogEvent(start.Add(326*time.Second), ExecutionActivity, "assistant", "2", "", "delta-280")
	replay.Sequence = 99
	w.Observe(replay)
	if got := w.Snapshot(start.Add(326 * time.Second)); got.State != ExecutionSuspectedStalled {
		t.Fatalf("心跳/重放不得恢复停滞: %+v", got)
	}
	got := w.Check(start.Add(340 * time.Second))
	if got.State != ExecutionCancelPending || got.StopReason != "stalled" {
		t.Fatalf("重复心跳下宽限耗尽应取消: %+v", got)
	}
	got = w.Check(start.Add(350 * time.Second))
	if got.State != ExecutionCancelUnconfirmed {
		t.Fatalf("停止确认窗口耗尽须可见，且不得重开宽限: %+v", got)
	}
}

func TestWatchdogConcurrentToolsAndWrongAttemptIsolation(t *testing.T) {
	w, start := watchdogFixture()
	w.Observe(watchdogEvent(start.Add(100*time.Second), ExecutionProgress, "tool_started", "1", "tool-a", "a-start"))
	w.Observe(watchdogEvent(start.Add(110*time.Second), ExecutionProgress, "tool_started", "1", "tool-b", "b-start"))
	w.Observe(watchdogEvent(start.Add(150*time.Second), ExecutionActivity, "tool_output", "1", "tool-a", "a-output"))
	wrong := watchdogEvent(start.Add(200*time.Second), ExecutionProgress, "tool_finished", "1", "tool-b", "wrong-attempt")
	wrong.AttemptID = "old-attempt"
	w.Observe(wrong)
	w.Check(start.Add(180 * time.Second))
	if got := w.NextCheck(); !got.Equal(start.Add(290 * time.Second)) {
		t.Fatalf("tool-a 活动不得替 tool-b 续期；下一检查 = %v", got)
	}
	w.Observe(watchdogEvent(start.Add(260*time.Second), ExecutionProgress, "tool_finished", "1", "tool-a", "a-finish"))
	w.Observe(watchdogEvent(start.Add(261*time.Second), ExecutionProgress, "tool_finished", "1", "tool-a", "a-finish"))
	if got := w.Snapshot(start.Add(261 * time.Second)); got.SoftRevisions != 1 {
		t.Fatalf("同一进展重放不得重复修订软目标: %+v", got)
	}
	if got := w.Check(start.Add(290 * time.Second)); got.State != ExecutionSuspectedStalled {
		t.Fatalf("仍存活的 tool-b 应独立到期: %+v", got)
	}
}

func TestWatchdogContinuousOutputNeverRenewsHardBudget(t *testing.T) {
	w, start := watchdogFixture()
	hard := w.hardDeadline
	for second := 30; second <= 600; second += 30 {
		at := start.Add(time.Duration(second) * time.Second)
		w.Observe(watchdogEvent(at, ExecutionActivity, "assistant", "1", "", fmt.Sprintf("delta-%d", second)))
		if second < 600 {
			w.Check(at)
		}
	}
	got := w.Check(start.Add(600 * time.Second))
	if got.State != ExecutionCancelPending || got.StopReason != "hard_deadline" || !got.HardDeadline.Equal(hard) {
		t.Fatalf("持续输出不得越过 600s 硬期限: %+v", got)
	}
	if w.Complete(start.Add(600 * time.Second)) {
		t.Fatal("硬期限到点后的成功返回只能审计，不得恢复发布权")
	}
	if got := w.Snapshot(start.Add(600 * time.Second)); got.State != ExecutionLateResult {
		t.Fatalf("晚结果状态 = %+v", got)
	}
}

func TestWatchdogToolGraceIsIndependentPerCall(t *testing.T) {
	w, start := watchdogFixture()
	w.Observe(watchdogEvent(start, ExecutionProgress, "tool_started", "1", "tool-a", "a-start"))
	w.Observe(watchdogEvent(start, ExecutionProgress, "tool_started", "1", "tool-b", "b-start"))
	w.Check(start.Add(180 * time.Second))
	w.Observe(watchdogEvent(start.Add(185*time.Second), ExecutionActivity, "tool_output", "1", "tool-a", "a-progress"))
	if got := w.Snapshot(start.Add(185 * time.Second)); got.State != ExecutionSuspectedStalled {
		t.Fatalf("tool-a 活动不得替 tool-b 重开宽限: %+v", got)
	}
	if got := w.NextCheck(); !got.Equal(start.Add(200 * time.Second)) {
		t.Fatalf("tool-b 的独立宽限应在 200s 到期: %v", got)
	}
	w.Observe(watchdogEvent(start.Add(195*time.Second), ExecutionActivity, "tool_output", "1", "tool-a", "a-more"))
	if got := w.Check(start.Add(200 * time.Second)); got.State != ExecutionCancelPending || got.StopReason != "stalled" {
		t.Fatalf("tool-b 宽限耗尽必须取消，不能由 tool-a 续期: %+v", got)
	}
}

func TestWatchdogRejectsStaleCallStageAndToolEvents(t *testing.T) {
	w, start := watchdogFixture()
	w.Observe(watchdogEvent(start, ExecutionStage, "model_call", "2", "", "call-2"))
	w.Observe(watchdogEvent(start.Add(time.Second), ExecutionStage, "model_call", "1", "", "call-1"))
	w.Observe(watchdogEvent(start.Add(2*time.Second), ExecutionProgress, "tool_started", "1", "old-tool", "old-start"))
	if w.currentCall != "2" {
		t.Fatalf("旧 model_call 不得回退当前调用: %q", w.currentCall)
	}
	if _, ok := w.tools["old-tool"]; ok {
		t.Fatal("旧 CallID 的工具不得进入当前调用监督")
	}
}
