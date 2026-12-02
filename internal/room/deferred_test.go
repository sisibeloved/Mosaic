package room

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attention"
	"github.com/sisibeloved/Mosaic/internal/outbox"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

type speechTestAdapter struct {
	name    string
	block   bool
	mu      sync.Mutex
	calls   int
	tasks   []agent.Task
	handles []*speechTestHandle
}

func (a *speechTestAdapter) Name() string { return a.name }
func (a *speechTestAdapter) Capabilities() agent.Capabilities {
	return agent.Capabilities{TaskRuns: true, MemoryCuration: true, ReplyOrPass: true}
}
func (a *speechTestAdapter) Boot(context.Context, agent.Profile) (agent.Session, error) {
	return &speechTestSession{adapter: a}, nil
}
func (a *speechTestAdapter) generateCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}
func (a *speechTestAdapter) release(body string) {
	a.mu.Lock()
	h := a.handles[0]
	a.mu.Unlock()
	h.results <- agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{"body": body, "declared_relations": []any{}}}
}
func (a *speechTestAdapter) releaseROP(body string) {
	a.mu.Lock()
	h := a.handles[0]
	a.mu.Unlock()
	h.results <- agent.Result{Block: "reply_or_pass_decision", Data: map[string]any{
		"action": "speak", "body": body, "public_rationale": "deferred answer", "declared_relations": []any{},
	}}
}

type speechTestSession struct{ adapter *speechTestAdapter }

func (s *speechTestSession) Run(ctx context.Context, task agent.Task) (agent.Handle, error) {
	switch task.Kind {
	case agent.KindEvaluateIntent:
		return resultHandle{result: agent.Result{Block: agent.BlockTurnIntent, Data: map[string]any{
			"action": "speak", "type": "answer", "public_rationale": "answer",
			"scores": map[string]any{"relevance": 1.0, "novelty": 1.0, "urgency": 1.0, "confidence": 1.0},
		}}}, nil
	case agent.KindReviewMemory:
		return resultHandle{result: agent.Result{Block: agent.BlockMemoryOps, Data: map[string]any{"ops": []any{}, "public_rationale": "none"}}}, nil
	case agent.KindReplyOrPass:
		s.adapter.mu.Lock()
		s.adapter.calls++
		s.adapter.tasks = append(s.adapter.tasks, task)
		s.adapter.mu.Unlock()
		if s.adapter.block {
			h := &speechTestHandle{ctx: ctx, results: make(chan agent.Result, 1)}
			s.adapter.mu.Lock()
			s.adapter.handles = append(s.adapter.handles, h)
			s.adapter.mu.Unlock()
			return h, nil
		}
		return resultHandle{result: agent.Result{Block: "reply_or_pass_decision", Data: map[string]any{
			"action": "speak", "body": "rop", "public_rationale": "answer", "declared_relations": []any{},
		}}}, nil
	case agent.KindGenerate:
		s.adapter.mu.Lock()
		s.adapter.calls++
		call := s.adapter.calls
		s.adapter.tasks = append(s.adapter.tasks, task)
		s.adapter.mu.Unlock()
		if s.adapter.block {
			h := &speechTestHandle{ctx: ctx, results: make(chan agent.Result, 1)}
			s.adapter.mu.Lock()
			s.adapter.handles = append(s.adapter.handles, h)
			s.adapter.mu.Unlock()
			return h, nil
		}
		return resultHandle{result: agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{
			"body": fmt.Sprintf("%s-%d", s.adapter.name, call), "declared_relations": []any{},
		}}}, nil
	default:
		return nil, fmt.Errorf("unexpected task kind %s", task.Kind)
	}
}
func (s *speechTestSession) Cancel(string) {}
func (s *speechTestSession) Close()        {}

type speechTestHandle struct {
	ctx     context.Context
	results chan agent.Result
}

func (h *speechTestHandle) Updates() <-chan agent.DraftUpdate {
	ch := make(chan agent.DraftUpdate)
	close(ch)
	return ch
}
func (h *speechTestHandle) ExecutionEvents() <-chan agent.ExecutionEvent {
	ch := make(chan agent.ExecutionEvent)
	close(ch)
	return ch
}
func (h *speechTestHandle) Cancel() {}
func (h *speechTestHandle) Result() (agent.Result, error) {
	return <-h.results, nil
}

type deferredFixture struct {
	store    *MemStore
	engine   *Engine
	a, b     *speechTestAdapter
	original protocol.Envelope
	ids      *atomic.Int64
}

func newDeferredFixture(t *testing.T) *deferredFixture {
	t.Helper()
	store := NewMemStore()
	thread := "thr_original"
	original := protocol.Envelope{
		EventID: "evt_original", TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventMessagePosted,
		ThreadID: &thread, SchemaVersion: 1, OccurredAt: testClock(), Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"},
		Visibility: protocol.Visibility{Kind: "public"}, Payload: []byte(`{"body":"original question"}`), Metadata: map[string]any{},
	}
	_, err := store.AppendEvents(context.Background(), []protocol.Envelope{
		{EventID: "evt_created", TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventRoomCreated,
			SchemaVersion: 1, OccurredAt: testClock(), Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"},
			Visibility: protocol.Visibility{Kind: "public"}, Payload: []byte(`{"display_name":"deferred"}`), Metadata: map[string]any{}},
		original,
	})
	if err != nil {
		t.Fatal(err)
	}
	a := &speechTestAdapter{name: "par_a", block: true}
	b := &speechTestAdapter{name: "par_b"}
	policy := agent.DefaultWatchdogPolicy()
	policy.StopConfirm = 20 * time.Millisecond
	sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
	_ = sup.RegisterFor("prof_a", a)
	_ = sup.RegisterFor("prof_b", b)
	ids := &atomic.Int64{}
	newID := func(prefix string) string {
		return fmt.Sprintf("%s_%d", prefix, ids.Add(1))
	}
	engine := NewEngine(EngineConfig{
		Store: store, Reader: store, Agents: sup,
		Seats: []AgentSeat{
			{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}},
			{ParticipantID: "par_b", Profile: agent.Profile{ProfileID: "prof_b", Adapter: "par_b"}},
		},
		ReactionWindow: time.Hour, SpeechWait: 20 * time.Millisecond,
		Clock: testClock, Now: time.Now, NewID: newID, Tenant: "ten_local",
	})
	t.Cleanup(func() { engine.Close(); sup.Shutdown() })
	return &deferredFixture{store: store, engine: engine, a: a, b: b, original: original, ids: ids}
}

func (f *deferredFixture) runA(t *testing.T) RunView {
	f.engine.runReaction(context.Background(), "room_deferred", false)
	for _, run := range RunsOf(runEvents(t, f.store, "room_deferred")) {
		if run.Assignee == "par_a" {
			return run
		}
	}
	return RunView{}
}

func agentSpeech(events []protocol.Envelope, participant string) []protocol.Envelope {
	var out []protocol.Envelope
	for _, event := range events {
		if event.Type == protocol.EventMessagePosted && event.Actor.ParticipantID == participant {
			out = append(out, event)
		}
	}
	return out
}

func waitDeferredTerminal(t *testing.T, f *deferredFixture, runID, status string) RunView {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		run, ok := runViewMaybe(f.store, "room_deferred", runID)
		if ok && run.Status == status && (status != "canceled" && status != "unknown" || run.Late) {
			return run
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, _ := runViewMaybe(f.store, "room_deferred", runID)
	t.Fatalf("后台 run 未到 %s（含晚审计）: %+v", status, run)
	return RunView{}
}

func TestRoomDeferredSpeechBFirstNewWaveThenAResumeOnce(t *testing.T) {
	f := newDeferredFixture(t)
	run := f.runA(t)
	if run.RunID == "" || run.Status != "running" {
		t.Fatalf("A 应以同一 run 后台续跑: %+v", run)
	}
	if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_b")); got != 1 {
		t.Fatalf("A 让位后 B 应先发: %d", got)
	}
	if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")); got != 0 {
		t.Fatalf("A 让位时不得以前台路径发布: %d", got)
	}
	for _, event := range f.store.RoomEvents("room_deferred") {
		if event.Type == protocol.EventRunRequested {
			var payload protocol.RunRequestedPayload
			if json.Unmarshal(event.Payload, &payload) == nil && payload.RunID == run.RunID {
				raw, _ := json.Marshal(event)
				f.engine.Deliver(context.Background(), outbox.Entry{RoomID: event.RoomID, Envelope: raw})
			}
		}
	}
	ordinary := f.original
	ordinary.EventID = "evt_ordinary"
	ordinary.ThreadID = nil
	ordinary.Payload = []byte(`{"body":"ordinary new message"}`)
	if _, err := f.store.AppendEvents(context.Background(), []protocol.Envelope{ordinary}); err != nil {
		t.Fatal(err)
	}
	f.engine.runReaction(context.Background(), "room_deferred", false)
	if got := f.a.generateCalls(); got != 1 {
		t.Fatalf("同座位后台期间不得在新波重跑 A: %d", got)
	}
	f.a.release("A deferred answer")
	run = waitDeferredTerminal(t, f, run.RunID, "completed")
	messages := agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")
	if len(messages) != 1 {
		t.Fatalf("A 补充正文至多一次: %d", len(messages))
	}
	var payload struct {
		ReplyTo *string `json:"reply_to"`
	}
	if err := json.Unmarshal(messages[0].Payload, &payload); err != nil || payload.ReplyTo == nil || *payload.ReplyTo != "evt_original" {
		t.Fatalf("A 必须显式引用原消息: %s", messages[0].Payload)
	}
	if messages[0].ThreadID == nil || *messages[0].ThreadID != "thr_original" {
		t.Fatalf("A 必须沿用原线程: %+v", messages[0].ThreadID)
	}
	if run.ResultEventID != messages[0].EventID {
		t.Fatalf("run 完成必须可追溯补充消息: %+v", run)
	}
	if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_b")); got != 2 {
		t.Fatalf("普通新波不得隐式取消 B 的正常发言: %d", got)
	}
}

func TestRoomDeferredSpeechCancelOrPauseResumePublishesNothing(t *testing.T) {
	for _, action := range []string{"cancel", "pause_resume"} {
		t.Run(action, func(t *testing.T) {
			f := newDeferredFixture(t)
			run := f.runA(t)
			if action == "cancel" {
				svc := newTestService(f.store)
				version, err := f.store.RoomVersion(context.Background(), "room_deferred")
				if err != nil {
					t.Fatal(err)
				}
				_, err = svc.ExecuteCommand(context.Background(), Actor{ParticipantID: "par_owner", Kind: "human"}, Command{
					RoomID: "room_deferred", CommandKind: "cancel_run", ExpectedRoomVersion: version,
					IdempotencyKey: validUUIDv7Suffix(120), IssuedAt: testClock(),
					Payload: mustJSON(map[string]any{"run_id": run.RunID, "reason": "user stop"}),
				})
				if err != nil {
					t.Fatalf("用户取消操作: %v", err)
				}
				f.engine.CancelRun(run.RunID)
			} else {
				paused := f.original
				paused.EventID = "evt_paused"
				paused.Type = protocol.EventRoomPaused
				paused.Payload = []byte(`{}`)
				if _, err := f.store.AppendEvents(context.Background(), []protocol.Envelope{paused}); err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(paused)
				f.engine.Deliver(context.Background(), outbox.Entry{RoomID: paused.RoomID, Envelope: raw})
				resumed := paused
				resumed.EventID = "evt_resumed"
				resumed.Type = protocol.EventRoomStarted
				if _, err := f.store.AppendEvents(context.Background(), []protocol.Envelope{resumed}); err != nil {
					t.Fatal(err)
				}
				raw, _ = json.Marshal(resumed)
				f.engine.Deliver(context.Background(), outbox.Entry{RoomID: resumed.RoomID, Envelope: raw})
			}
			f.a.release("late A")
			run = waitDeferredTerminal(t, f, run.RunID, "canceled")
			if !run.Late || run.ResultBody != "late A" {
				t.Fatalf("停止后的晚结果必须只审计: %+v", run)
			}
			if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")); got != 0 {
				t.Fatalf("显式取消/暂停恢复后不得发布 A: %d", got)
			}
		})
	}
}

func TestRoomDeferredSpeechRestartUnknownDoesNotRerunOrPublish(t *testing.T) {
	f := newDeferredFixture(t)
	run := f.runA(t)
	restarted := NewEngine(EngineConfig{
		Store: f.store, Reader: f.store, Agents: agent.NewSupervisor(), Seats: nil,
		Clock: testClock, Now: time.Now, NewID: func(prefix string) string { return prefix + "_restart" }, Tenant: "ten_local",
	})
	t.Cleanup(restarted.Close)
	restarted.RecoverRuns()
	if got := f.a.generateCalls(); got != 1 {
		t.Fatalf("重启未知不得重新派发: %d", got)
	}
	f.a.release("unknown late")
	run = waitDeferredTerminal(t, f, run.RunID, "unknown")
	if !run.Late {
		t.Fatalf("重启后的晚结果只能补审计: %+v", run)
	}
	if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")); got != 0 {
		t.Fatalf("unknown 尝试不得恢复发布权: %d", got)
	}
}

func TestRoomDeferredSpeechCompletionRacePublishesAtMostOnce(t *testing.T) {
	f := newDeferredFixture(t)
	f.a.block = false
	policy := defaultChatPolicy()
	policy.SpeechWait = 0
	for i := 0; i < 20; i++ {
		timing := newWaveTiming()
		outcome := f.engine.revealCandidate(context.Background(), "room_deferred", "rnd_race", f.original,
			attention.Selection{ParticipantID: "par_a", Rank: 1}, 1, "evt_intent_race", agent.Context{}, policy, timing)
		if outcome == revealAbort {
			t.Fatal("同刻竞态不得因存储仲裁中止")
		}
		deadline := time.Now().Add(time.Second)
		for len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != i+1 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")); got != i+1 {
			t.Fatalf("第 %d 次同刻完成/让位必须恰发布一次: %d", i, got)
		}
		for f.engine.deferredBusy("room_deferred", "par_a") && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if f.engine.deferredBusy("room_deferred", "par_a") {
			t.Fatal("后台终态后应及时释放同座位隔离")
		}
	}
	if got := f.a.generateCalls(); got != 20 {
		t.Fatalf("每次竞态只能复用当次单一尝试: %d", got)
	}
}

func TestRoomDeferredROPReusesAttemptAndPublishesOnce(t *testing.T) {
	f := newDeferredFixture(t)
	type ropResult struct {
		remaining []AgentSeat
		published int
		silent    int
	}
	done := make(chan ropResult, 1)
	go func() {
		remaining, published, silent := f.engine.runReplyOrPass(context.Background(), "room_deferred", "rnd_rop", f.original,
			map[string]string{"par_a": "direct_mention"}, []AgentSeat{{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}}}, agent.Context{})
		done <- ropResult{remaining: remaining, published: published, silent: silent}
	}()
	select {
	case result := <-done:
		if result.published != 0 || len(result.remaining) != 0 {
			t.Fatalf("ROP 让位不得立即发布或改走两阶段重提: %+v", result)
		}
	case <-time.After(time.Second):
		f.a.releaseROP("unblock old implementation")
		t.Fatal("ROP 仍阻塞顺序发言，未接入让位")
	}
	var run RunView
	for _, candidate := range RunsOf(runEvents(t, f.store, "room_deferred")) {
		if candidate.Assignee == "par_a" {
			run = candidate
		}
	}
	if run.RunID == "" || run.Status != "running" {
		t.Fatalf("ROP 让位后应保留运行中的原尝试: %+v", run)
	}
	f.a.releaseROP("ROP deferred answer")
	run = waitDeferredTerminal(t, f, run.RunID, "completed")
	messages := agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")
	if len(messages) != 1 || messages[0].Metadata["path"] != "reply_or_pass" || messages[0].Metadata["deferred_attempt_id"] != run.RunID {
		t.Fatalf("ROP 补发须恰一次且保留路径/尝试元数据: %+v", messages)
	}
	var payload struct {
		ReplyTo *string `json:"reply_to"`
	}
	if err := json.Unmarshal(messages[0].Payload, &payload); err != nil || payload.ReplyTo == nil || *payload.ReplyTo != "evt_original" {
		t.Fatalf("ROP 补发必须引用原消息: %s", messages[0].Payload)
	}
	if f.a.generateCalls() != 1 {
		t.Fatal("ROP 让位不得重提")
	}
}
