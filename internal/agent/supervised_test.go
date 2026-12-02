package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type controlledResult struct {
	result Result
	err    error
}

type controlledHandle struct {
	events  chan ExecutionEvent
	results chan controlledResult
	cancel  chan struct{}
	once    sync.Once
}

func newControlledHandle() *controlledHandle {
	return &controlledHandle{events: make(chan ExecutionEvent), results: make(chan controlledResult, 1), cancel: make(chan struct{})}
}
func (h *controlledHandle) Updates() <-chan DraftUpdate {
	ch := make(chan DraftUpdate)
	close(ch)
	return ch
}
func (h *controlledHandle) ExecutionEvents() <-chan ExecutionEvent { return h.events }
func (h *controlledHandle) Result() (Result, error) {
	result := <-h.results
	return result.result, result.err
}
func (h *controlledHandle) Cancel() { h.once.Do(func() { close(h.cancel) }) }

type controlledAdapter struct{ handle *controlledHandle }

func (a *controlledAdapter) Name() string { return "controlled" }
func (a *controlledAdapter) Capabilities() Capabilities {
	return Capabilities{}
}
func (a *controlledAdapter) Boot(context.Context, Profile) (Session, error) {
	return &controlledSession{handle: a.handle}, nil
}

type controlledSession struct{ handle *controlledHandle }

func (s *controlledSession) Run(context.Context, Task) (Handle, error) { return s.handle, nil }
func (s *controlledSession) Cancel(string)                             {}
func (s *controlledSession) Close()                                    {}

func supervisedPolicy() WatchdogPolicy {
	policy := DefaultWatchdogPolicy()
	policy.FirstResponse = time.Hour
	policy.StreamSilence = time.Hour
	policy.Tool = time.Hour
	policy.Grace = time.Hour
	policy.StopConfirm = 20 * time.Millisecond
	return policy
}

func TestSupervisorLateSuccessfulResultIsAuditOnly(t *testing.T) {
	handle := newControlledHandle()
	statuses := make(chan ExecutionStatus, 16)
	policy := supervisedPolicy()
	policy.StopConfirm = 200 * time.Millisecond
	sup := NewSupervisor(WithWatchdogPolicy(policy), WithExecutionStatusSink(func(_ Task, status ExecutionStatus) {
		statuses <- status
	}))
	if err := sup.Register(&controlledAdapter{handle: handle}); err != nil {
		t.Fatal(err)
	}
	h, err := sup.Submit(context.Background(), Profile{ProfileID: "p", Adapter: "controlled"}, Task{
		TaskID: "late", Kind: KindGenerate, AttemptID: "late", Deadline: time.Now().Add(40 * time.Millisecond),
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(80 * time.Millisecond)
		handle.results <- controlledResult{result: Result{Block: BlockPublicDraft, Data: map[string]any{"body": "must not publish"}}}
	}()
	if _, err := h.Result(); !errors.Is(err, ErrExecutionLate) {
		t.Fatalf("硬期限后的成功结果不得交给发布方: %v", err)
	}
	for {
		select {
		case status := <-statuses:
			if status.State == ExecutionLateResult {
				return
			}
		case <-time.After(time.Second):
			t.Fatal("晚结果未留下审计状态")
		}
	}
}

func TestSupervisorCancelUnconfirmedThenLateResult(t *testing.T) {
	handle := newControlledHandle()
	statuses := make(chan ExecutionStatus, 16)
	sup := NewSupervisor(WithWatchdogPolicy(supervisedPolicy()), WithExecutionStatusSink(func(_ Task, status ExecutionStatus) {
		statuses <- status
	}))
	_ = sup.Register(&controlledAdapter{handle: handle})
	h, err := sup.Submit(context.Background(), Profile{ProfileID: "p", Adapter: "controlled"}, Task{
		TaskID: "stop", Kind: KindGenerate, AttemptID: "stop", Deadline: time.Now().Add(5 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Cancel()
	select {
	case <-handle.cancel:
	case <-time.After(time.Second):
		t.Fatal("取消未传到原执行器")
	}
	if _, err := h.Result(); !errors.Is(err, ErrCancelUnconfirmed) {
		t.Fatalf("停止回执丢失须返回取消未确认: %v", err)
	}
	handle.results <- controlledResult{result: Result{Block: BlockPublicDraft, Data: map[string]any{"body": "late"}}}
	seenLate := false
	for !seenLate {
		select {
		case status := <-statuses:
			if status.State == ExecutionLateResult {
				seenLate = true
			}
		case <-time.After(time.Second):
			t.Fatal("取消未确认后的晚结果未审计")
		}
	}
	if _, err := h.Result(); !errors.Is(err, ErrCancelUnconfirmed) {
		t.Fatal("晚结果不得改写调用方已收到的取消未确认")
	}
}
