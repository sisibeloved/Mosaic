package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/room"
)

func executionStatusSink(dataDir string, draft room.DraftSink, seat room.SeatStatusSink) func(agent.Task, agent.ExecutionStatus) {
	dir := filepath.Join(dataDir, "metrics")
	_ = os.MkdirAll(dir, 0o700)
	path := filepath.Join(dir, "execution-stages.jsonl")
	return func(task agent.Task, status agent.ExecutionStatus) {
		row := map[string]any{
			"ts": time.Now().UTC().Format(time.RFC3339Nano), "run_id": status.RunID,
			"task_id": task.TaskID, "attempt_id": status.AttemptID, "participant_id": task.ParticipantID,
			"purpose": task.Purpose, "kind": task.Kind, "state": status.State, "phase": status.Phase,
			"observation": status.Observation, "waiting_seconds": status.WaitingSeconds,
			"soft_target": status.SoftTarget, "hard_deadline": status.HardDeadline,
			"budget_source": status.BudgetSource, "soft_revisions": status.SoftRevisions,
			"stop_reason": status.StopReason,
		}
		if raw, err := json.Marshal(row); err == nil {
			metricMu.Lock()
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.Write(append(raw, '\n'))
				_ = f.Close()
			}
			metricMu.Unlock()
		}
		if task.RoomID == "" || strings.HasPrefix(task.RoomID, "mrun:") {
			return
		}
		switch status.State {
		case agent.ExecutionDelayed, agent.ExecutionSuspectedStalled, agent.ExecutionCancelPending:
			if draft != nil {
				draft(task.RoomID, task.ParticipantID, agent.DraftUpdate{Kind: "stage", Stage: string(status.State)})
			}
		case agent.ExecutionRunning:
			if draft != nil && !status.LastActivityAt.IsZero() {
				draft(task.RoomID, task.ParticipantID, agent.DraftUpdate{Kind: "stage", Stage: "generating"})
			}
		case agent.ExecutionCancelUnconfirmed, agent.ExecutionLateResult:
			if seat != nil {
				detail := fmt.Sprintf("phase=%s waiting=%ds reason=%s hard_deadline=%s source=%s",
					status.Phase, status.WaitingSeconds, status.StopReason, status.HardDeadline.UTC().Format(time.RFC3339), status.BudgetSource)
				seat(task.RoomID, task.ParticipantID, string(status.State), detail)
			}
		}
	}
}
