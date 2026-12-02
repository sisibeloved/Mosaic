package room

import (
	"context"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attention"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

type captureRunAdapter struct {
	tasks chan agent.Task
}

func (a *captureRunAdapter) Name() string { return "capture_run" }
func (a *captureRunAdapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{TaskRuns: true}
}
func (a *captureRunAdapter) Boot(context.Context, agent.Profile) (agent.Session, error) {
	return &captureRunSession{tasks: a.tasks}, nil
}

type captureRunSession struct{ tasks chan agent.Task }

func (s *captureRunSession) Run(_ context.Context, task agent.Task) (agent.Handle, error) {
	s.tasks <- task
	return echoRunHandle{body: "ok"}, nil
}
func (s *captureRunSession) Cancel(string) {}
func (s *captureRunSession) Close()        {}

func TestRoomRunProductionEntryPasses600SecondBudget(t *testing.T) {
	store := NewMemStore()
	if _, err := store.AppendEvents(context.Background(), []protocol.Envelope{{
		EventID: "evt_room", TenantID: "ten_local", RoomID: "room_budget", Type: protocol.EventRoomCreated,
		Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"}, Payload: []byte(`{}`), Metadata: map[string]any{},
	}}); err != nil {
		t.Fatal(err)
	}
	adapter := &captureRunAdapter{tasks: make(chan agent.Task, 1)}
	sup := agent.NewSupervisor()
	if err := sup.Register(adapter); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(EngineConfig{
		Store: store, Reader: store, Agents: sup,
		Seats:          []AgentSeat{{ParticipantID: "par_agent", Profile: agent.Profile{ProfileID: "prof_agent", Adapter: "capture_run"}}},
		RunTimeoutFunc: func() time.Duration { return 600 * time.Second },
		Clock:          testClock, Now: time.Now, NewID: func(string) string { return "evt_budget" }, Tenant: "ten_local",
	})
	t.Cleanup(eng.Close)
	before := time.Now()
	req := protocol.RunRequestedPayload{RunID: "run_budget", Assignee: "par_agent", Instruction: "long", Requester: "par_owner"}
	eng.LaunchRun("room_budget", req)

	select {
	case task := <-adapter.tasks:
		if task.Purpose != agent.PurposeRoomRun || task.BudgetSource != agent.BudgetSourceRoomSetting {
			t.Fatalf("用途/来源未进入生产任务: %+v", task)
		}
		remaining := task.Deadline.Sub(before)
		if remaining < 599*time.Second || remaining > 601*time.Second {
			t.Fatalf("房间 600s 硬期限 = %v", remaining)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("生产入口未提交任务")
	}
	for _, event := range runEvents(t, store, "room_budget") {
		if event.Envelope.Type != protocol.EventRunStarted {
			continue
		}
		if event.Envelope.Metadata["budget_source"] != agent.BudgetSourceRoomSetting {
			t.Fatalf("run.started 未持久化预算来源: %+v", event.Envelope.Metadata)
		}
		raw, _ := event.Envelope.Metadata["hard_deadline"].(string)
		deadline, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil || deadline.Sub(before) < 599*time.Second {
			t.Fatalf("run.started 未持久化实际硬期限: %+v", event.Envelope.Metadata)
		}
	}
}

type historyRetryAdapter struct{ session *historyRetrySession }

func newHistoryRetryAdapter() *historyRetryAdapter {
	a := &historyRetryAdapter{}
	a.session = &historyRetrySession{tasks: make(chan agent.Task, 2)}
	return a
}
func (a *historyRetryAdapter) Name() string { return "history_retry" }
func (a *historyRetryAdapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{}
}
func (a *historyRetryAdapter) Boot(context.Context, agent.Profile) (agent.Session, error) {
	return a.session, nil
}

type historyRetrySession struct {
	tasks chan agent.Task
	calls int
}

func (s *historyRetrySession) Run(_ context.Context, task agent.Task) (agent.Handle, error) {
	s.tasks <- task
	s.calls++
	if s.calls == 1 {
		return resultHandle{result: agent.Result{Block: agent.BlockHistoryRequest, Data: map[string]any{"history_query": "earlier"}}}, nil
	}
	return resultHandle{result: agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{"body": "done", "declared_relations": []any{}}}}, nil
}
func (s *historyRetrySession) Cancel(string) {}
func (s *historyRetrySession) Close()        {}

type resultHandle struct{ result agent.Result }

func (h resultHandle) Updates() <-chan agent.DraftUpdate { return nil }
func (h resultHandle) Cancel()                           {}
func (h resultHandle) Result() (agent.Result, error)     { return h.result, nil }

func TestRoomGenerateHistoryRetryReusesAttemptAndDeadline(t *testing.T) {
	store := NewMemStore()
	adapter := newHistoryRetryAdapter()
	sup := agent.NewSupervisor()
	if err := sup.Register(adapter); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(EngineConfig{
		Store: store, Reader: store, Agents: sup,
		Seats: []AgentSeat{{ParticipantID: "par_agent", Profile: agent.Profile{ProfileID: "prof_agent", Adapter: "history_retry"}}},
		Clock: testClock, Now: time.Now, NewID: func(prefix string) string { return prefix + "_budget" }, Tenant: "ten_local",
	})
	t.Cleanup(eng.Close)
	result, ok := eng.runGenerate(context.Background(), "room_budget", "round_budget", protocol.Envelope{EventID: "evt_original"},
		attention.Selection{ParticipantID: "par_agent"}, protocol.Envelope{EventID: "evt_grant"}, "grant_budget", agent.Context{}, defaultChatPolicy())
	if !ok || result.Block != agent.BlockPublicDraft {
		t.Fatalf("历史重提应完成: ok=%v result=%+v", ok, result)
	}
	first, second := <-adapter.session.tasks, <-adapter.session.tasks
	if first.AttemptID == "" || first.AttemptID != second.AttemptID {
		t.Fatalf("历史重提须复用同一尝试: first=%q second=%q", first.AttemptID, second.AttemptID)
	}
	if first.Deadline.IsZero() || !first.Deadline.Equal(second.Deadline) {
		t.Fatalf("历史重提不得重建硬预算: first=%v second=%v", first.Deadline, second.Deadline)
	}
	for _, task := range []agent.Task{first, second} {
		if task.Purpose != agent.PurposeRoomChat || task.BudgetSource != agent.BudgetSourceRuntimeChatDefault {
			t.Fatalf("群聊用途/默认来源缺失: %+v", task)
		}
	}
}
