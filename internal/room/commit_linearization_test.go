package room

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

type commitPauseStore struct {
	*MemStore
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *commitPauseStore) AppendEventsIf(ctx context.Context, events []protocol.Envelope, version int64) ([]protocol.Envelope, error) {
	for _, event := range events {
		if event.Type == protocol.EventMessagePosted && (event.Metadata["deferred_attempt_id"] != nil || event.Metadata["path"] == "reply_or_pass") {
			s.once.Do(func() { close(s.entered) })
			select {
			case <-s.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return s.MemStore.AppendEventsIf(ctx, events, version)
}

func TestDeferredCommitLinearizesSeatRemoval(t *testing.T) {
	f := newDeferredFixture(t)
	store := &commitPauseStore{MemStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.engine.cfg.Store = store
	if run := f.runA(t); run.RunID == "" {
		t.Fatal("deferred 未启动")
	}
	f.a.release("old seat")
	select {
	case <-store.entered:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("正文 CAS 未进入")
	}
	removed := make(chan struct{})
	go func() {
		f.engine.SetSeats([]AgentSeat{{ParticipantID: "par_b", Profile: agent.Profile{ProfileID: "prof_b", Adapter: "par_b"}}})
		close(removed)
	}()
	orderedBefore := false
	select {
	case <-removed:
		orderedBefore = true
	case <-time.After(120 * time.Millisecond):
	}
	close(store.release)
	select {
	case <-removed:
	case <-time.After(2 * time.Second):
		t.Fatal("撤位与提交叠锁死锁")
	}
	waitDeferredRelease(t, f)
	if orderedBefore && len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatal("撤位完成后仍追加旧座位正文")
	}
}

func TestDeferredCommitLinearizesEngineClose(t *testing.T) {
	f := newDeferredFixture(t)
	store := &commitPauseStore{MemStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.engine.cfg.Store = store
	if run := f.runA(t); run.RunID == "" {
		t.Fatal("deferred 未启动")
	}
	f.a.release("close race")
	select {
	case <-store.entered:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("正文 CAS 未进入")
	}
	closed := make(chan struct{})
	go func() {
		f.engine.Close()
		close(closed)
	}()
	orderedBefore := false
	select {
	case <-closed:
		orderedBefore = true
	case <-time.After(120 * time.Millisecond):
	}
	close(store.release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close 与提交叠锁死锁")
	}
	if orderedBefore && len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0 {
		t.Fatal("Close 完成后仍追加旧正文")
	}
}

func TestROPCommitLinearizesSeatRemoval(t *testing.T) {
	f := newDeferredFixture(t)
	f.a.block = false
	store := &commitPauseStore{MemStore: f.store, entered: make(chan struct{}), release: make(chan struct{})}
	f.engine.cfg.Store = store
	done := make(chan int, 1)
	go func() {
		_, published, _ := f.engine.runReplyOrPass(context.Background(), "room_deferred", "rnd_rop_commit", f.original,
			map[string]string{"par_a": "direct_mention"}, []AgentSeat{{ParticipantID: "par_a", Profile: agent.Profile{ProfileID: "prof_a", Adapter: "par_a"}}}, agent.Context{})
		done <- published
	}()
	select {
	case <-store.entered:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("ROP 正文 CAS 未进入")
	}
	removed := make(chan struct{})
	go func() {
		f.engine.SetSeats([]AgentSeat{{ParticipantID: "par_b", Profile: agent.Profile{ProfileID: "prof_b", Adapter: "par_b"}}})
		close(removed)
	}()
	orderedBefore := false
	select {
	case <-removed:
		orderedBefore = true
	case <-time.After(120 * time.Millisecond):
	}
	close(store.release)
	select {
	case <-removed:
	case <-time.After(2 * time.Second):
		t.Fatal("ROP 与撤位叠锁死锁")
	}
	published := <-done
	if orderedBefore && (published != 0 || len(agentSpeech(f.store.RoomEvents("room_deferred"), "par_a")) != 0) {
		t.Fatal("同步 ROP 在撤位完成后仍发布")
	}
}
