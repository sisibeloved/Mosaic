package room

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/protocol"
)

// Model a storage writer waiting for its transaction slot. No competing
// event changes the version, so a CAS retry cannot catch the expiry.
type blockedRunWriter struct {
	*MemStore
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockedRunWriter) AppendEventsIf(ctx context.Context, events []protocol.Envelope, version int64) ([]protocol.Envelope, error) {
	for _, e := range events {
		if e.Type == protocol.EventMessagePosted && e.Actor.Kind == "agent" {
			s.once.Do(func() { close(s.entered) })
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.release:
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	return s.MemStore.AppendEventsIf(ctx, events, version)
}

func TestRunResultCannotCommitAfterWaitingPastHardDeadline(t *testing.T) {
	mem := NewMemStore()
	e := m41Engine(t, mem)
	store := &blockedRunWriter{MemStore: mem, entered: make(chan struct{}), release: make(chan struct{})}
	e.cfg.Store = store
	e.cfg.RunTimeoutFunc = func() time.Duration { return 200 * time.Millisecond }
	ctx := context.Background()
	const roomID = "room_commit_acceptance"
	req := protocol.RunRequestedPayload{RunID: "run_commit", Assignee: "par_echo", Instruction: "test", Requester: "par_owner"}
	_, err := mem.AppendEvents(ctx, []protocol.Envelope{
		{RoomID: roomID, EventID: "created", Type: protocol.EventRoomCreated, Payload: []byte("{}")},
		{RoomID: roomID, EventID: "requested", Type: protocol.EventRunRequested, Payload: mustJSON(req)},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.LaunchRun(roomID, req)
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		close(store.release)
		t.Fatal("result did not reach the storage writer")
	}
	time.Sleep(225 * time.Millisecond)
	close(store.release)
	stop := time.Now().Add(2 * time.Second)
	for time.Now().Before(stop) {
		history := runEvents(t, mem, roomID)
		for _, ev := range history {
			if ev.Envelope.Type == protocol.EventMessagePosted {
				t.Fatalf("writer published after hard deadline: %s", ev.Envelope.Payload)
			}
		}
		for _, r := range RunsOf(history) {
			if r.RunID == req.RunID && (r.Late || r.Status == "failed" || r.Status == "canceled" || r.Status == "unknown") {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("expired commit produced no terminal or late audit event")
}
