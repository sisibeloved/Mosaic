package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	missionrun "github.com/sisibeloved/Mosaic/internal/run"
)

type missionBudgetAdapter struct{ tasks chan agent.Task }

func (a *missionBudgetAdapter) Name() string { return "echo" }
func (a *missionBudgetAdapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{}
}
func (a *missionBudgetAdapter) Boot(context.Context, agent.Profile) (agent.Session, error) {
	return &missionBudgetSession{tasks: a.tasks}, nil
}

type missionBudgetSession struct{ tasks chan agent.Task }

func (s *missionBudgetSession) Run(_ context.Context, task agent.Task) (agent.Handle, error) {
	s.tasks <- task
	return missionBudgetHandle{}, nil
}
func (s *missionBudgetSession) Cancel(string) {}
func (s *missionBudgetSession) Close()        {}

type missionBudgetHandle struct{}

func (missionBudgetHandle) Updates() <-chan agent.DraftUpdate { return nil }
func (missionBudgetHandle) Cancel()                           {}
func (missionBudgetHandle) Result() (agent.Result, error) {
	return agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{"body": "done"}}, nil
}

func TestSupervisorExecutorPassesMissionAbsoluteBudget(t *testing.T) {
	adapter := &missionBudgetAdapter{tasks: make(chan agent.Task, 1)}
	sup := agent.NewSupervisor()
	if err := sup.Register(adapter); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Shutdown)
	executor := supervisorExecutor{supervisor: sup}
	deadline := time.Now().Add(60 * time.Second).Truncate(time.Second)
	body, err := executor.Submit(context.Background(), missionrun.ExecutionInput{
		RunID: "run_60", MissionID: "mi_60", AgentID: "ag_60", AttemptID: "run_60:1",
		HardDeadline: deadline, BudgetSource: missionrun.BudgetSourceMissionContract,
		Inline: map[string]any{"objective": "finish"},
	})
	if err != nil || body != "done" {
		t.Fatalf("Mission 生产提交失败: body=%q err=%v", body, err)
	}
	task := <-adapter.tasks
	if task.Purpose != agent.PurposeMission || task.AttemptID != "run_60:1" || task.BudgetSource != missionrun.BudgetSourceMissionContract {
		t.Fatalf("Mission 用途/尝试/来源未到达 Supervisor: %+v", task)
	}
	if !task.Deadline.Equal(deadline) {
		t.Fatalf("Mission 绝对期限被改写: got %v want %v", task.Deadline, deadline)
	}
}

type lateMissionHandle struct {
	results chan agent.Result
	cancel  chan struct{}
}

func (h *lateMissionHandle) Updates() <-chan agent.DraftUpdate { return nil }
func (h *lateMissionHandle) ExecutionEvents() <-chan agent.ExecutionEvent {
	ch := make(chan agent.ExecutionEvent)
	close(ch)
	return ch
}
func (h *lateMissionHandle) Cancel() {
	select {
	case <-h.cancel:
	default:
		close(h.cancel)
	}
}
func (h *lateMissionHandle) Result() (agent.Result, error) { return <-h.results, nil }

type lateMissionAdapter struct{ handle *lateMissionHandle }

func (a *lateMissionAdapter) Name() string { return "echo" }
func (a *lateMissionAdapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{}
}
func (a *lateMissionAdapter) Boot(context.Context, agent.Profile) (agent.Session, error) {
	return &lateMissionSession{handle: a.handle}, nil
}

type lateMissionSession struct{ handle *lateMissionHandle }

func (s *lateMissionSession) Run(context.Context, agent.Task) (agent.Handle, error) {
	return s.handle, nil
}
func (s *lateMissionSession) Cancel(string) {}
func (s *lateMissionSession) Close()        {}

func TestSupervisorExecutorUnconfirmedWaitsActualLateResult(t *testing.T) {
	raw := &lateMissionHandle{results: make(chan agent.Result, 1), cancel: make(chan struct{})}
	policy := agent.DefaultWatchdogPolicy()
	policy.StopConfirm = 20 * time.Millisecond
	sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
	if err := sup.Register(&lateMissionAdapter{handle: raw}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Shutdown)
	executor := supervisorExecutor{supervisor: sup}
	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		body, err := executor.Submit(context.Background(), missionrun.ExecutionInput{
			RunID: "run_unconfirmed", AgentID: "ag_x", AttemptID: "run_unconfirmed:1",
			HardDeadline: time.Now().Add(30 * time.Millisecond), BudgetSource: missionrun.BudgetSourceRuntimeDefault,
			Inline: map[string]any{},
		})
		done <- result{body: body, err: err}
	}()
	<-raw.cancel
	time.Sleep(40 * time.Millisecond)
	select {
	case got := <-done:
		t.Fatalf("取消未确认不得冒充真实退出返回: %+v", got)
	case <-time.After(20 * time.Millisecond):
	}
	raw.results <- agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{"body": "actual late body"}}
	got := <-done
	if !errors.Is(got.err, missionrun.ErrExecutionStopped) || got.body != "actual late body" {
		t.Fatalf("实际晚结果应仅进入 Mission 停止审计并释放 lease: %+v", got)
	}
}
