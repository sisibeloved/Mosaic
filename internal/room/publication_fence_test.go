package room

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attention"
	"github.com/sisibeloved/Mosaic/internal/doc"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

type deferredWindowStore struct {
	*MemStore
	once sync.Once
	hook func()
	all  bool
}

func (s *deferredWindowStore) AppendEventsIf(ctx context.Context, envs []protocol.Envelope, expected int64) ([]protocol.Envelope, error) {
	for _, event := range envs {
		if event.Type == protocol.EventMessagePosted && (s.all || event.Metadata["deferred_attempt_id"] != "") {
			first := false
			s.once.Do(func() {
				s.hook()
				first = true
			})
			if first {
				return nil, ErrVersionConflict
			}
		}
	}
	return s.MemStore.AppendEventsIf(ctx, envs, expected)
}

func TestDeferredPublishWindowRechecksCancellation(t *testing.T) {
	f := newDeferredFixture(t)
	run := f.runA(t)
	store := &deferredWindowStore{MemStore: f.store}
	store.hook = func() {
		_, _ = f.store.AppendEvents(context.Background(), []protocol.Envelope{{
			EventID: "evt_window_cancel", TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventRunCanceled,
			Actor:   protocol.Actor{ParticipantID: "par_owner", Kind: "human"},
			Payload: mustJSON(protocol.RunCanceledPayload{RunID: run.RunID, Reason: "cancel in CAS window"}), Metadata: map[string]any{},
		}})
	}
	f.engine.cfg.Store = store
	f.a.release("must not publish")
	waitDeferredRelease(t, f)
	if got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")); got != 0 {
		t.Fatalf("取消落库后的 deferred 正文不得发布: %d", got)
	}
}

func TestDeferredPublishWindowAuthorizationMatrix(t *testing.T) {
	for _, tc := range []struct {
		name      string
		action    func(*deferredFixture, RunView)
		published bool
	}{
		{name: "seat_change_after_commit_allowed", published: true, action: func(f *deferredFixture, _ RunView) {
			go f.engine.SetSeats([]AgentSeat{{ParticipantID: "par_b", Profile: agent.Profile{ProfileID: "prof_b", Adapter: "par_b"}}})
		}},
		{name: "close_after_commit_allowed", published: true, action: func(f *deferredFixture, _ RunView) {
			go f.engine.Close()
		}},
		{name: "pause_resume", published: false, action: func(f *deferredFixture, _ RunView) {
			for _, typ := range []string{protocol.EventRoomPaused, protocol.EventRoomStarted} {
				_, _ = f.store.AppendEvents(context.Background(), []protocol.Envelope{{
					EventID: "evt_window_" + typ, TenantID: "ten_local", RoomID: "room_deferred", Type: typ,
					Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"}, Payload: []byte(`{}`), Metadata: map[string]any{},
				}})
			}
		}},
		{name: "ordinary_new_round", published: true, action: func(f *deferredFixture, _ RunView) {
			roundID := "rnd_ordinary_window"
			_, _ = f.store.AppendEvents(context.Background(), []protocol.Envelope{{
				EventID: "evt_window_round", TenantID: "ten_local", RoomID: "room_deferred", Type: protocol.EventRoundOpened,
				CorrelationID: &roundID, Actor: protocol.Actor{ParticipantID: "system", Kind: "system"},
				Payload: mustJSON(protocol.RoundOpenedPayload{RoundID: roundID, StimulusEventID: "evt_ordinary"}), Metadata: map[string]any{},
			}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeferredFixture(t)
			run := f.runA(t)
			store := &deferredWindowStore{MemStore: f.store}
			store.hook = func() { tc.action(f, run) }
			f.engine.cfg.Store = store
			f.a.release("deferred result")
			waitDeferredRelease(t, f)
			got := len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a"))
			if tc.published && got != 1 {
				t.Fatalf("普通新波不得取消 deferred 补充: %d", got)
			}
			if !tc.published && got != 0 {
				t.Fatalf("失效 deferred 不得发布: %d", got)
			}
		})
	}
}

func waitDeferredRelease(t *testing.T, f *deferredFixture) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for f.engine.deferredBusy("room_deferred", "par_a") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if f.engine.deferredBusy("room_deferred", "par_a") {
		t.Fatal("deferred attempt did not settle")
	}
}

func TestForegroundPublishRechecksHardDeadline(t *testing.T) {
	f := newDeferredFixture(t)
	f.a.block = false
	store := &deferredWindowStore{MemStore: f.store, all: true}
	store.hook = func() { time.Sleep(60 * time.Millisecond) }
	f.engine.cfg.Store = store
	policy := defaultChatPolicy()
	policy.SpeechWait = time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	outcome := f.engine.revealCandidate(ctx, "room_deferred", "rnd_deadline", f.original,
		attention.Selection{ParticipantID: "par_a", Rank: 1}, 1, "evt_intent_deadline", agent.Context{}, policy, newWaveTiming())
	if outcome == revealPublished || len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatal("前台生成结果虽先到，期限后的正文 CAS 也不得发布")
	}
}

type slowMessageStore struct {
	*MemStore
	delay time.Duration
	once  sync.Once
}

func (s *slowMessageStore) AppendEventsIf(ctx context.Context, envs []protocol.Envelope, expected int64) ([]protocol.Envelope, error) {
	for _, event := range envs {
		if event.Type == protocol.EventMessagePosted && event.Actor.Kind == "agent" {
			first := false
			s.once.Do(func() {
				time.Sleep(s.delay)
				first = true
			})
			if first {
				return nil, ErrVersionConflict
			}
		}
	}
	return s.MemStore.AppendEventsIf(ctx, envs, expected)
}
func (s *slowMessageStore) AppendEvents(ctx context.Context, envs []protocol.Envelope) ([]protocol.Envelope, error) {
	for _, event := range envs {
		if event.Type == protocol.EventMessagePosted && event.Actor.Kind == "agent" {
			time.Sleep(s.delay)
		}
	}
	return s.MemStore.AppendEvents(ctx, envs)
}

func TestIndependentRunPublishRechecksHardDeadline(t *testing.T) {
	base := NewMemStore()
	store := &slowMessageStore{MemStore: base, delay: 60 * time.Millisecond}
	_, _ = base.AppendEvents(context.Background(), []protocol.Envelope{
		{
			EventID: "evt_run_deadline_room", TenantID: "ten_local", RoomID: "room_run_deadline", Type: protocol.EventRoomCreated,
			Actor: protocol.Actor{ParticipantID: "par_owner", Kind: "human"}, Payload: []byte(`{}`), Metadata: map[string]any{},
		},
		{
			EventID: "evt_run_deadline_requested", TenantID: "ten_local", RoomID: "room_run_deadline", Type: protocol.EventRunRequested,
			Actor:   protocol.Actor{ParticipantID: "par_owner", Kind: "human"},
			Payload: mustJSON(protocol.RunRequestedPayload{RunID: "run_deadline", Assignee: "par_agent", Instruction: "deadline", Requester: "par_owner"}), Metadata: map[string]any{},
		},
	})
	adapter := &captureRunAdapter{tasks: make(chan agent.Task, 1)}
	sup := agent.NewSupervisor()
	_ = sup.Register(adapter)
	eng := NewEngine(EngineConfig{
		Store: store, Reader: base, Agents: sup,
		Seats:          []AgentSeat{{ParticipantID: "par_agent", Profile: agent.Profile{ProfileID: "prof_agent", Adapter: "capture_run"}}},
		RunTimeoutFunc: func() time.Duration { return 30 * time.Millisecond },
		Clock:          testClock, Now: time.Now, NewID: counterNewID(), Tenant: "ten_local",
	})
	t.Cleanup(eng.Close)
	req := protocol.RunRequestedPayload{RunID: "run_deadline", Assignee: "par_agent", Instruction: "deadline", Requester: "par_owner"}
	eng.LaunchRun("room_run_deadline", req)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if run, ok := runViewMaybe(base, "room_run_deadline", req.RunID); ok && run.Status != "running" && run.Status != "requested" {
			if run.Status != "canceled" || !run.Late {
				t.Fatalf("独立 run 应取消并只留迟到审计: %+v", run)
			}
			if len(agentSpeech(base.RoomEvents("room_run_deadline"), "par_agent")) != 0 {
				t.Fatal("独立 run 在期限后不得发布正文")
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, _ := runViewMaybe(base, "room_run_deadline", req.RunID)
	t.Fatalf("独立 run 未在提交窗口后收口: %+v", run)
}

func TestROPPublishRechecksHardDeadline(t *testing.T) {
	f := newDeferredFixture(t)
	f.a.block = false
	store := &slowMessageStore{MemStore: f.store, delay: 60 * time.Millisecond}
	f.engine.cfg.Store = store
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, published, _ := f.engine.runReplyOrPass(ctx, "room_deferred", "rnd_rop_deadline", f.original,
		map[string]string{"par_a": "direct_mention"}, []AgentSeat{{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}}}, agent.Context{})
	if published != 0 || len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatal("即时 ROP 在提交期限后不得发布")
	}
}

func TestDeferredROPPublishRechecksHardDeadline(t *testing.T) {
	f := newDeferredFixture(t)
	done := make(chan struct{})
	go func() {
		_, _, _ = f.engine.runReplyOrPass(context.Background(), "room_deferred", "rnd_rop_deadline", f.original,
			map[string]string{"par_a": "direct_mention"}, []AgentSeat{{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}}}, agent.Context{})
		close(done)
	}()
	<-done
	var speech *deferredSpeech
	f.engine.deferredMu.Lock()
	for _, candidate := range f.engine.deferred {
		speech = candidate
	}
	f.engine.deferredMu.Unlock()
	if speech == nil {
		t.Fatal("ROP 未进入后台")
	}
	speech.budget.Deadline = time.Now().Add(-time.Second)
	f.a.releaseROP("late ROP")
	waitDeferredRelease(t, f)
	if len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatal("deferred ROP 在提交期限后不得发布")
	}
}

type sideEffectSpy struct{ calls atomic.Int32 }

func (s *sideEffectSpy) CreateDoc(context.Context, doc.Actor, string, []protocol.DocBlock, string, string) (*doc.CommandResult, error) {
	s.calls.Add(1)
	return nil, nil
}
func (s *sideEffectSpy) CommitRevision(context.Context, doc.Actor, string, int64, []protocol.DocOp, string, string) (*doc.CommandResult, error) {
	s.calls.Add(1)
	return nil, nil
}
func (s *sideEffectSpy) CreateSheetDoc(context.Context, doc.Actor, string, []protocol.SheetCell, string, string) (*doc.CommandResult, error) {
	s.calls.Add(1)
	return nil, nil
}
func (s *sideEffectSpy) CommitSheetRevision(context.Context, doc.Actor, string, int64, []protocol.SheetOp, string, string) (*doc.CommandResult, error) {
	s.calls.Add(1)
	return nil, nil
}
func (s *sideEffectSpy) GetDoc(context.Context, string) (doc.DocState, error) {
	s.calls.Add(1)
	return doc.DocState{}, nil
}

func TestRejectedPublishHasNoDocOrSheetSideEffects(t *testing.T) {
	f := newDeferredFixture(t)
	spy := &sideEffectSpy{}
	f.engine.cfg.Docs = spy
	f.engine.cfg.Sheets = spy
	draft := agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{
		"body": "must not publish", "declared_relations": []any{},
		"doc_ops":   []any{map[string]any{"op": "create", "title": "orphan", "blocks": []any{}}},
		"sheet_ops": []any{map[string]any{"op": "create", "title": "orphan", "cells": []any{}}},
	}}
	outcome := f.engine.publishMessage(context.Background(), "room_deferred", "rnd_side_effect", f.original,
		attention.Selection{ParticipantID: "par_a", Rank: 1}, protocol.Envelope{EventID: "evt_side_effect_grant"}, "grant_side_effect", draft, 1,
		deferredPublishOptions{hardDeadline: time.Now().Add(-time.Second), attemptID: "run_side_effect"})
	if outcome == revealPublished {
		t.Fatal("期限拒绝不得发布")
	}
	if spy.calls.Load() != 0 {
		t.Fatalf("拒绝发布仍执行文档/表格副作用: %d", spy.calls.Load())
	}
}
