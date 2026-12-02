package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

func TestExecutionStatusSinkProjectsSanitizedUIAndSamples(t *testing.T) {
	dir := t.TempDir()
	var phases []string
	var seats []string
	sink := executionStatusSink(dir,
		func(_, _ string, update agent.DraftUpdate) { phases = append(phases, update.Stage) },
		func(_, _, status, _ string) { seats = append(seats, status) },
	)
	task := agent.Task{TaskID: "task", RoomID: "room", ParticipantID: "par_a", AttemptID: "attempt", Kind: agent.KindGenerate, Purpose: agent.PurposeRoomChat}
	base := agent.ExecutionStatus{
		RunID: "room", AttemptID: "attempt", Phase: agent.PhaseModelStream,
		HardDeadline: time.Date(2026, 11, 25, 12, 10, 0, 0, time.UTC), WaitingSeconds: 320,
	}
	base.State = agent.ExecutionDelayed
	sink(task, base)
	base.State = agent.ExecutionCancelUnconfirmed
	base.StopReason = "stalled"
	sink(task, base)
	base.State = agent.ExecutionLateResult
	base.StopReason = "hard_deadline"
	sink(task, base)
	if len(phases) != 1 || phases[0] != string(agent.ExecutionDelayed) {
		t.Fatalf("延迟应进入现有阶段帧: %v", phases)
	}
	if len(seats) != 2 || seats[0] != string(agent.ExecutionCancelUnconfirmed) || seats[1] != string(agent.ExecutionLateResult) {
		t.Fatalf("取消未确认/晚结果应进入座位状态: %v", seats)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "metrics", "execution-stages.jsonl"))
	if err != nil {
		t.Fatalf("读取阶段样本: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("样本行数 = %d, want 3", len(lines))
	}
	for i, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("样本 %d 非 JSON: %v", i, err)
		}
		if _, ok := row["body"]; ok {
			t.Fatalf("样本不得携带正文: %v", row)
		}
		if _, ok := row["text"]; ok {
			t.Fatalf("样本不得携带草稿文本: %v", row)
		}
		if row["attempt_id"] != "attempt" || row["phase"] != agent.PhaseModelStream || row["waiting_seconds"] != float64(320) {
			t.Fatalf("阶段样本身份/等待时长缺失: %v", row)
		}
	}
}
