package room

import (
	"context"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

func cancelRoomRunForTest(t *testing.T, f *deferredFixture, runID string) {
	t.Helper()
	_, err := f.store.AppendEvents(context.Background(), []protocol.Envelope{{
		EventID: "evt_cancel_" + runID, TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventRunCanceled,
		Actor:   protocol.Actor{ParticipantID: "par_owner", Kind: "human"},
		Payload: mustJSON(protocol.RunCanceledPayload{RunID: runID, Reason: "test cancel"}), Metadata: map[string]any{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.engine.CancelRun(runID)
}

func TestIndependentRunCancelUnconfirmedLateSuccessPersisted(t *testing.T) {
	base := NewMemStore()
	adapter := &speechTestAdapter{name: "par_a", block: true}
	policy := agent.DefaultWatchdogPolicy()
	policy.StopConfirm = 20 * time.Millisecond
	sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
	_ = sup.RegisterFor("prof_a", adapter)
	eng := NewEngine(EngineConfig{
		Store: base, Reader: base, Agents: sup,
		Seats:          []AgentSeat{{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}}},
		RunTimeoutFunc: func() time.Duration { return 5 * time.Second },
		Clock:          testClock, Now: time.Now, NewID: counterNewID(), Tenant: "ten_local",
	})
	t.Cleanup(func() { eng.Close(); sup.Shutdown() })
	req := protocol.RunRequestedPayload{RunID: "run_late", Assignee: "par_a", Instruction: "late", Requester: "par_owner"}
	_, err := base.AppendEvents(context.Background(), []protocol.Envelope{
		{EventID: "evt_late_room", TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventRoomCreated,
			Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"}, Payload: []byte(`{}`), Metadata: map[string]any{}},
		{EventID: "evt_late_requested", TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventRunRequested,
			Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"}, Payload: mustJSON(req), Metadata: map[string]any{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.LaunchRun("room_deferred", req)
	deadline := time.Now().Add(time.Second)
	for {
		adapter.mu.Lock()
		ready := len(adapter.handles) > 0
		adapter.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not start")
		}
		time.Sleep(time.Millisecond)
	}
	cancelRoomRunForTest(t, &deferredFixture{store: base, engine: eng}, req.RunID)
	time.Sleep(100 * time.Millisecond)
	adapter.release("actual late body")
	for time.Now().Before(deadline) {
		run, ok := runViewMaybe(base, "room_deferred", req.RunID)
		if ok && run.Status == "canceled" && run.Late {
			if run.ResultBody != "actual late body" {
				t.Fatalf("实际晚正文未持久化: %+v", run)
			}
			if len(agentSpeech(base.RoomEvents("room_deferred"), "par_a")) != 0 {
				t.Fatal("取消未确认后的真实晚结果不得发布")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, _ := runViewMaybe(base, "room_deferred", req.RunID)
	t.Fatalf("缺少取消未确认后的持久晚结果: %+v", run)
}

func TestDeferredCancelUnconfirmedLateSuccessPersisted(t *testing.T) {
	f := newDeferredFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	f.engine.runReaction(ctx, "room_deferred", false)
	var run RunView
	for _, candidate := range RunsOf(runEvents(t, f.store, "room_deferred")) {
		if candidate.Assignee == "par_a" {
			run = candidate
		}
	}
	cancelRoomRunForTest(t, f, run.RunID)
	time.Sleep(100 * time.Millisecond)
	f.a.release("actual deferred late")
	run = waitDeferredTerminal(t, f, run.RunID, "canceled")
	if run.ResultBody != "actual deferred late" || len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatalf("deferred 晚结果必须只审计: %+v", run)
	}
}

func TestDeferredROPCancelUnconfirmedLateSuccessPersisted(t *testing.T) {
	f := newDeferredFixture(t)
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	go func() {
		_, _, _ = f.engine.runReplyOrPass(ctx, "room_deferred", "rnd_rop_late", f.original,
			map[string]string{"par_a": "direct_mention"}, []AgentSeat{{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}}}, agent.Context{})
		close(done)
	}()
	<-done
	var run RunView
	for _, candidate := range RunsOf(runEvents(t, f.store, "room_deferred")) {
		if candidate.Assignee == "par_a" {
			run = candidate
		}
	}
	cancelRoomRunForTest(t, f, run.RunID)
	time.Sleep(100 * time.Millisecond)
	f.a.releaseROP("actual ROP late")
	run = waitDeferredTerminal(t, f, run.RunID, "canceled")
	if run.ResultBody != "actual ROP late" || len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatalf("deferred ROP 晚结果必须只审计: %+v", run)
	}
}
