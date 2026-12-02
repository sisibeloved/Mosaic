package agent

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
)

type TaskPurpose string

const (
	PurposeRoomChat TaskPurpose = "room_chat"
	PurposeRoomRun  TaskPurpose = "room_run"
	PurposeMission  TaskPurpose = "mission"
)

const (
	BudgetSourceParent                = "parent_deadline"
	BudgetSourceTaskDeadline          = "task_deadline"
	BudgetSourceAdapterConfig         = "adapter_config"
	BudgetSourceRoomSetting           = "room_run_setting"
	BudgetSourceMissionContract       = "mission_contract"
	BudgetSourceRuntimeChatDefault    = "runtime_chat_default"
	BudgetSourceRuntimeRunDefault     = "runtime_run_default"
	BudgetSourceRuntimeMissionDefault = "runtime_default"
)

const (
	DefaultRoomChatBudget = 10 * time.Minute
	DefaultRoomRunBudget  = 10 * time.Minute
	DefaultMissionBudget  = 30 * time.Minute
)

func PrepareTaskBudget(ctx context.Context, task Task, fallback time.Duration) Task {
	return prepareTaskBudgetAt(ctx, task, fallback, time.Now())
}

func prepareTaskBudgetAt(ctx context.Context, task Task, fallback time.Duration, now time.Time) Task {
	if task.AttemptID == "" {
		task.AttemptID = task.TaskID
	}
	if task.Deadline.IsZero() {
		budget := fallback
		switch task.Purpose {
		case PurposeRoomChat:
			budget, task.BudgetSource = DefaultRoomChatBudget, BudgetSourceRuntimeChatDefault
		case PurposeRoomRun:
			budget, task.BudgetSource = DefaultRoomRunBudget, BudgetSourceRuntimeRunDefault
		case PurposeMission:
			budget, task.BudgetSource = DefaultMissionBudget, BudgetSourceRuntimeMissionDefault
		default:
			if budget > 0 && task.BudgetSource == "" {
				task.BudgetSource = BudgetSourceAdapterConfig
			}
		}
		if budget > 0 {
			task.Deadline = now.Add(budget)
		}
	} else if task.BudgetSource == "" {
		task.BudgetSource = BudgetSourceTaskDeadline
	}
	if parent, ok := ctx.Deadline(); ok && (task.Deadline.IsZero() || parent.Before(task.Deadline)) {
		task.Deadline = parent
		task.BudgetSource = BudgetSourceParent
	}
	return task
}

func WithTaskBudget(ctx context.Context, task Task, fallback time.Duration) (Task, context.Context, context.CancelFunc) {
	return withTaskBudgetAt(ctx, task, fallback, time.Now())
}

func withTaskBudgetAt(ctx context.Context, task Task, fallback time.Duration, now time.Time) (Task, context.Context, context.CancelFunc) {
	task = prepareTaskBudgetAt(ctx, task, fallback, now)
	if task.Deadline.IsZero() {
		taskCtx, cancel := context.WithCancel(ctx)
		return task, taskCtx, cancel
	}
	taskCtx, cancel := context.WithDeadline(ctx, task.Deadline)
	return task, taskCtx, cancel
}

func GenerateBudgetPrompt(task Task, now time.Time) string {
	if task.Deadline.IsZero() {
		return "You are on a hard wall-clock budget for this turn (about 2 minutes, including any tool use): tools are fine for quick lookups, but keep to a few calls and finish within the budget — if deeper research would run over, answer from what you already have."
	}
	remaining := task.Deadline.Sub(now)
	seconds := int64(0)
	if remaining > 0 {
		seconds = int64(math.Ceil(remaining.Seconds()))
	}
	source := task.BudgetSource
	if source == "" {
		source = BudgetSourceTaskDeadline
	}
	return fmt.Sprintf("You are on a hard wall-clock budget for this turn: %d seconds remain (absolute hard deadline %s, source %s), including any tool use and correction or history retries: tools are fine for quick lookups, but keep to a few calls and finish within this same budget — if deeper research would run over, answer from what you already have.", seconds, task.Deadline.UTC().Format(time.RFC3339), source)
}

func GenerateInstructionWithBudget(instruction string, task Task, now time.Time) string {
	return strings.Replace(instruction, "{{BUDGET}}", GenerateBudgetPrompt(task, now), 1)
}
