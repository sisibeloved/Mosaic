package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type budgetBootProbe struct {
	bootDeadline atomic.Int64
	dispatched   atomic.Bool
}

func (p *budgetBootProbe) Name() string               { return "budget-boot-probe" }
func (p *budgetBootProbe) Capabilities() Capabilities { return Capabilities{} }

func (p *budgetBootProbe) Boot(ctx context.Context, _ Profile) (Session, error) {
	if deadline, ok := ctx.Deadline(); ok {
		p.bootDeadline.Store(deadline.UnixNano())
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(120 * time.Millisecond):
		return p, nil
	}
}

func (p *budgetBootProbe) Run(context.Context, Task) (Handle, error) {
	p.dispatched.Store(true)
	return nil, errors.New("dispatched after startup")
}
func (*budgetBootProbe) Cancel(string) {}
func (*budgetBootProbe) Close()        {}

func TestBudgetExpiresDuringSessionBoot(t *testing.T) {
	sup := NewSupervisor()
	t.Cleanup(sup.Shutdown)
	probe := new(budgetBootProbe)
	if err := sup.Register(probe); err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(30 * time.Millisecond)
	_, err := sup.Submit(context.Background(), Profile{Adapter: probe.Name()}, Task{
		TaskID: "slow-boot", Kind: KindGenerate, Deadline: end,
	})
	if err == nil || probe.bootDeadline.Load() != end.UnixNano() || probe.dispatched.Load() {
		t.Fatalf("deadline=%v boot deadline=%v dispatched=%v err=%v", end, time.Unix(0, probe.bootDeadline.Load()), probe.dispatched.Load(), err)
	}
}

func TestFinalOnlyObservationSurvivesPhaseSilence(t *testing.T) {
	assertQuietExecutionCompletes(t, ExecutionObservation, "final_only")
}

// Kimi 2.7.2 can remain silent after its version header until the first
// completed tool or assistant message arrives.
func TestVersionHeaderAloneDoesNotEnableStallCancellation(t *testing.T) {
	assertQuietExecutionCompletes(t, ExecutionHeartbeat, "system.version")
}

func TestMissingEventStreamSurvivesPhaseSilence(t *testing.T) {
	assertQuietExecutionCompletes(t, "", "")
}

func TestParentCancellationStartsStopConfirmation(t *testing.T) {
	sup := NewSupervisor(WithWatchdogPolicy(supervisedPolicy()))
	t.Cleanup(sup.Shutdown)
	raw := newControlledHandle()
	adapter := &controlledAdapter{handle: raw}
	if err := sup.Register(adapter); err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, err := sup.Submit(parent, Profile{Adapter: adapter.Name()}, Task{
		TaskID: "parent-stop", Kind: KindGenerate, Deadline: time.Now().Add(10 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	// The executor keeps running despite its context. The host must still
	// revoke this attempt's result and report the missing acknowledgment.
	defer func() { raw.results <- controlledResult{result: Result{Block: BlockPublicDraft}} }()
	done := make(chan error, 1)
	go func() {
		_, err := h.Result()
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCancelUnconfirmed) {
			t.Fatalf("unacknowledged parent cancellation returned %v", err)
		}
	case <-time.After(400 * time.Millisecond):
		t.Fatal("parent cancellation did not start the stop confirmation window")
	}
}

func assertQuietExecutionCompletes(t *testing.T, kind ExecutionEventKind, name string) {
	t.Helper()
	policy := supervisedPolicy()
	policy.FirstResponse = 20 * time.Millisecond
	policy.Grace = 10 * time.Millisecond
	sup := NewSupervisor(WithWatchdogPolicy(policy))
	t.Cleanup(sup.Shutdown)
	raw := newControlledHandle()
	raw.events = make(chan ExecutionEvent, 1)
	adapter := &controlledAdapter{handle: raw}
	if err := sup.Register(adapter); err != nil {
		t.Fatal(err)
	}
	h, err := sup.Submit(context.Background(), Profile{Adapter: adapter.Name()}, Task{
		TaskID: "opaque", AttemptID: "opaque", Kind: KindGenerate, Deadline: time.Now().Add(5 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if kind == "" {
		close(raw.events)
	} else {
		raw.events <- ExecutionEvent{AttemptID: "opaque", Kind: kind, Name: name, ObservedAt: time.Now()}
	}
	select {
	case <-raw.cancel:
		raw.results <- controlledResult{err: context.Canceled}
		t.Fatalf("executor with only %s was canceled during unobservable silence before its hard deadline", name)
	case <-time.After(120 * time.Millisecond):
	}
	raw.results <- controlledResult{result: Result{Block: BlockPublicDraft}}
	if _, err := h.Result(); err != nil {
		t.Fatal(err)
	}
}
