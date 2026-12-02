package run

import (
	"context"
	"testing"
	"time"
)

type unexpectedRetry struct{ calls int }

func (e *unexpectedRetry) Submit(context.Context, ExecutionInput) (string, error) {
	e.calls++
	return "reran an unconfirmed job", nil
}

func TestExpiredLeaseDoesNotAuthorizeRetryOfUnconfirmedMission(t *testing.T) {
	f, clock, _ := newWallFixture(t)
	ctx := context.Background()
	ref := MissionRef{MissionID: "mi_unknown", OwnerAgentID: "ag_x", WallClockSeconds: 60}
	f.missions.refs[ref.MissionID] = ref
	exec := &unconfirmedMissionExec{started: make(chan struct{})}
	f.svc.executor = exec
	f.svc.stopGrace = 20 * time.Millisecond
	done := make(chan Run, 1)
	go func() {
		r, _ := f.svc.ExecuteMission(ctx, ref)
		done <- r
	}()
	select {
	case <-exec.started:
	case <-time.After(time.Second):
		t.Fatal("initial attempt did not enter the executor")
	}
	clock.Set("2026-11-03T12:01:01Z")
	f.svc.ScanOnce(ctx)
	select {
	case run := <-done:
		if run.State != StateCanceled {
			t.Fatalf("business outcome = %s, want canceled", run.State)
		}
	case <-time.After(time.Second):
		t.Fatal("hard deadline did not stop the initial attempt")
	}
	// No guest stop acknowledgment or user disposition has arrived. A
	// subsequently available lease must not authorize running the job again.
	clock.Set("2026-11-04T12:00:00Z")
	if f.missions.status[ref.MissionID] == "ready" {
		f.missions.ready = []MissionRef{ref}
	}
	retry := &unexpectedRetry{}
	f.svc.executor = retry
	f.svc.ScanOnce(ctx)
	runs, err := f.svc.store.ListRunsByMission(ctx, ref.MissionID)
	if err != nil || retry.calls != 0 || len(runs) != 1 {
		t.Fatalf("unconfirmed job was redelivered: executor calls=%d attempts=%d err=%v", retry.calls, len(runs), err)
	}
}
