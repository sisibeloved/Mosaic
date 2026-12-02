package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTaskBudgetUsesEarlierParentDeadline(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	parent, cancel := context.WithDeadline(context.Background(), now.Add(45*time.Second))
	defer cancel()
	task, taskCtx, stop := withTaskBudgetAt(parent, Task{
		Purpose: PurposeRoomRun, Deadline: now.Add(10 * time.Minute), BudgetSource: BudgetSourceRoomSetting,
	}, 180*time.Second, now)
	defer stop()
	if !task.Deadline.Equal(now.Add(45*time.Second)) || task.BudgetSource != BudgetSourceParent {
		t.Fatalf("父期限须优先且来源可审计: %+v", task)
	}
	deadline, ok := taskCtx.Deadline()
	if !ok || !deadline.Equal(task.Deadline) {
		t.Fatalf("Context 期限 = %v, %v；任务期限 = %v", deadline, ok, task.Deadline)
	}
}

func TestTaskBudgetPurposeDefaultsAndLegacyFallback(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		purpose  TaskPurpose
		fallback time.Duration
		want     time.Duration
		source   string
	}{
		{PurposeRoomChat, 0, 10 * time.Minute, BudgetSourceRuntimeChatDefault},
		{PurposeRoomRun, 0, 10 * time.Minute, BudgetSourceRuntimeRunDefault},
		{PurposeMission, 0, 30 * time.Minute, BudgetSourceRuntimeMissionDefault},
		{"", 180 * time.Second, 180 * time.Second, BudgetSourceAdapterConfig},
	} {
		task, _, stop := withTaskBudgetAt(context.Background(), Task{Purpose: tc.purpose}, tc.fallback, now)
		if !task.Deadline.Equal(now.Add(tc.want)) || task.BudgetSource != tc.source {
			t.Errorf("purpose=%q deadline=%v source=%q, want %v/%q", tc.purpose, task.Deadline, task.BudgetSource, now.Add(tc.want), tc.source)
		}
		stop()
	}
}

func TestRoomRun600SecondsOverridesLegacyAdapterLimit(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	task, taskCtx, stop := withTaskBudgetAt(context.Background(), Task{
		Purpose: PurposeRoomRun, Deadline: now.Add(600 * time.Second), BudgetSource: BudgetSourceRoomSetting,
	}, 180*time.Second, now)
	defer stop()
	remaining := task.Deadline.Sub(now)
	if remaining != 600*time.Second || task.BudgetSource != BudgetSourceRoomSetting {
		t.Fatalf("600s 房间预算被旧 180s 内限截断: remaining=%v source=%q", remaining, task.BudgetSource)
	}
	if deadline, _ := taskCtx.Deadline(); !deadline.Equal(now.Add(600 * time.Second)) {
		t.Fatalf("执行 Context 未使用房间硬期限: %v", deadline)
	}
}

func TestGenerateBudgetPromptUsesAbsoluteRemainingBudget(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	note := GenerateBudgetPrompt(Task{
		Deadline: now.Add(600 * time.Second), BudgetSource: BudgetSourceRoomSetting,
	}, now)
	for _, want := range []string{"600 seconds", "2026-11-25T12:10:00Z", BudgetSourceRoomSetting} {
		if !strings.Contains(note, want) {
			t.Fatalf("实际预算提示缺少 %q: %s", want, note)
		}
	}
	if strings.Contains(note, "about 2 minutes") {
		t.Fatalf("明确期限时不得再写旧约 2 分钟: %s", note)
	}
}
