package run

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type defaultResultExec struct {
	started chan struct{}
	release chan execResult
	input   ExecutionInput
}

func (e *defaultResultExec) Submit(_ context.Context, in ExecutionInput) (string, error) {
	e.input = in
	close(e.started)
	result := <-e.release
	return result.block, result.err
}

func TestRuntimeDefaultDeadlineArbitratesSuccessAndError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		result  execResult
		outcome string
	}{
		{name: "success", result: execResult{block: "late success"}, outcome: "ok"},
		{name: "error", result: execResult{err: errors.New("late failure")}, outcome: "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, clock, _ := newWallFixture(t)
			exec := &defaultResultExec{started: make(chan struct{}), release: make(chan execResult, 1)}
			f.svc.executor = exec
			ref := MissionRef{MissionID: "mi_default_" + tc.name, OwnerAgentID: "ag_x"}
			f.missions.refs[ref.MissionID] = ref
			done := make(chan Run, 1)
			go func() {
				r, _ := f.svc.ExecuteMission(context.Background(), ref)
				done <- r
			}()
			<-exec.started
			clock.Set(exec.input.HardDeadline.Add(time.Millisecond).UTC().Format(time.RFC3339Nano))
			f.svc.ScanOnce(context.Background())
			exec.release <- tc.result
			var run Run
			select {
			case run = <-done:
			case <-time.After(time.Second):
				t.Fatal("默认硬期限未触发停止收尾")
			}
			if run.State != StateCanceled || run.Deadline != "" || run.ResultBlock != "" {
				t.Fatalf("默认期限须统一为 canceled 且合同字段为空、正文不落: %+v", run)
			}
			events, _ := f.svc.store.RunEvents(context.Background(), run.RunID)
			cause, late := false, false
			for _, event := range events {
				if event.EventType == EventCanceled && event.Payload["cause"] == CauseWallClockExceeded {
					cause = true
				}
				if event.EventType == EventLateResult && event.Payload["outcome"] == tc.outcome && event.Payload["published"] == false {
					late = true
				}
			}
			if !cause || !late {
				t.Fatalf("默认期限须记录 wall_clock_exceeded 与实际结果审计: %+v", events)
			}
			if f.leases.releasedCount() != 1 {
				t.Fatal("真实结果到达后才应释放 lease")
			}
		})
	}
}

type unconfirmedMissionExec struct{ started chan struct{} }

func (e *unconfirmedMissionExec) Submit(ctx context.Context, _ ExecutionInput) (string, error) {
	close(e.started)
	<-ctx.Done()
	return "", ErrExecutionUnconfirmed
}

func TestCancelUnconfirmedPersistsUnknownAndHoldsLease(t *testing.T) {
	f := newFixture(t)
	exec := &unconfirmedMissionExec{started: make(chan struct{})}
	f.svc.executor = exec
	f.svc.stopGrace = 20 * time.Millisecond
	done := make(chan Run, 1)
	go func() {
		r, _ := f.svc.ExecuteMission(context.Background(), MissionRef{MissionID: "mi_a", OwnerAgentID: "ag_x"})
		done <- r
	}()
	<-exec.started
	f.missions.status["mi_a"] = "paused"
	f.svc.SignalStopByMission(context.Background(), "mi_a", "pause")
	var run Run
	select {
	case run = <-done:
	case <-time.After(time.Second):
		t.Fatal("停止确认窗口后应返回持久未知，而不是等待或伪装退出")
	}
	if run.State != StateCanceled || !strings.Contains(run.ErrorText, "未知") {
		t.Fatalf("取消未确认须保持 canceled + 未知: %+v", run)
	}
	if f.leases.releasedCount() != 0 {
		t.Fatal("取消未确认不得当作真实退出释放 lease")
	}
	stored, ok, err := f.svc.store.RunByID(context.Background(), run.RunID)
	if err != nil || !ok || !strings.Contains(stored.ErrorText, "未知") || stored.ResultBlock != "" {
		t.Fatalf("取消未确认必须有持久未知表达: ok=%v err=%v run=%+v", ok, err, stored)
	}
}

func TestCancelUnconfirmedActualLateResultAuditedAndReleasesLease(t *testing.T) {
	f := newFixture(t)
	exec := &defaultResultExec{started: make(chan struct{}), release: make(chan execResult, 1)}
	f.svc.executor = exec
	f.svc.stopGrace = 20 * time.Millisecond
	done := make(chan Run, 1)
	go func() {
		r, _ := f.svc.ExecuteMission(context.Background(), MissionRef{MissionID: "mi_a", OwnerAgentID: "ag_x"})
		done <- r
	}()
	<-exec.started
	f.missions.status["mi_a"] = "paused"
	f.svc.SignalStopByMission(context.Background(), "mi_a", "pause")
	var run Run
	select {
	case run = <-done:
	case <-time.After(time.Second):
		t.Fatal("确认窗口后应先返回持久未知")
	}
	if run.State != StateCanceled || !strings.Contains(run.ErrorText, "未知") || f.leases.releasedCount() != 0 {
		t.Fatalf("实际结果到达前不得推断退出或释放 lease: %+v released=%d", run, f.leases.releasedCount())
	}
	exec.release <- execResult{block: "actual late body"}
	deadline := time.Now().Add(time.Second)
	for f.leases.releasedCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.leases.releasedCount() != 1 {
		t.Fatal("真实结果到达后 lease 仍未释放")
	}
	events, _ := f.svc.store.RunEvents(context.Background(), run.RunID)
	found := false
	for _, event := range events {
		if event.EventType == EventLateResult && event.Payload["outcome"] == "ok" && event.Payload["preview"] == "actual late body" && event.Payload["published"] == false {
			found = true
		}
	}
	if !found {
		t.Fatal("真实晚结果未持久审计")
	}
	if run.ResultBlock != "" {
		t.Fatal("晚结果不得恢复发布或写入 ResultBlock")
	}
}

func TestAwaitLateUnknownKeepsLeaseAndUnknown(t *testing.T) {
	f, clock, _ := newWallFixture(t)
	exec := &defaultResultExec{started: make(chan struct{}), release: make(chan execResult, 1)}
	f.svc.executor = exec
	f.svc.stopGrace = 15 * time.Millisecond
	ctx := context.Background()
	ref := MissionRef{MissionID: "mi_async_unknown", OwnerAgentID: "ag_x", WallClockSeconds: 60}
	f.missions.refs[ref.MissionID] = ref
	done := make(chan Run, 1)
	go func() {
		r, _ := f.svc.ExecuteMission(ctx, ref)
		done <- r
	}()
	<-exec.started
	clock.Set("2026-11-03T12:01:01.000000000Z")
	f.svc.ScanOnce(ctx)
	var run Run
	select {
	case run = <-done:
	case <-time.After(time.Second):
		t.Fatal("停止未完成")
	}
	exec.release <- execResult{err: ErrExecutionUnconfirmed}
	time.Sleep(100 * time.Millisecond)
	if f.leases.releasedCount() != 0 {
		t.Fatal("未知回执不得释放 lease")
	}
	stored, _, _ := f.svc.store.RunByID(ctx, run.RunID)
	if !strings.Contains(stored.ErrorText, "未确认") {
		t.Fatalf("未知回执不得改写成已确认: %+v", stored)
	}
	events, _ := f.svc.store.RunEvents(ctx, run.RunID)
	for _, event := range events {
		if event.EventType == EventLateResult && event.Payload["outcome"] == "unconfirmed" {
			t.Fatal("未知不得写成 late_result 已确认结果")
		}
	}
}
