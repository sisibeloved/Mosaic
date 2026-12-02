package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	ErrExecutionLate     = errors.New("agent: execution result arrived after stop")
	ErrCancelUnconfirmed = errors.New("agent: cancellation unconfirmed")
)

type ExecutionStatusHandle interface {
	ExecutionStatus() ExecutionStatus
}

type ExecutionConfirmationHandle interface {
	ConfirmedResult() (Result, error)
}

type supervisedResult struct {
	result Result
	err    error
}

type supervisedHandle struct {
	underlying   Handle
	parentCtx    context.Context
	task         Task
	watchdog     *Watchdog
	sink         func(Task, ExecutionStatus)
	parentCancel context.CancelFunc
	stopCh       chan string
	done         chan struct{}
	statusCh     chan ExecutionStatus
	statusMu     sync.RWMutex
	latest       ExecutionStatus
	resultMu     sync.RWMutex
	result       Result
	err          error
	actualDone   chan struct{}
	actualResult Result
	actualErr    error
	finishOnce   sync.Once
}

func newSupervisedHandle(ctx context.Context, task Task, underlying Handle, policy WatchdogPolicy, sink func(Task, ExecutionStatus), parentCancel ...context.CancelFunc) *supervisedHandle {
	h := &supervisedHandle{
		underlying: underlying, parentCtx: ctx, task: task, watchdog: NewWatchdog(task, policy, time.Now()), sink: sink,
		stopCh: make(chan string, 1), done: make(chan struct{}), actualDone: make(chan struct{}), statusCh: make(chan ExecutionStatus, 64),
	}
	if len(parentCancel) > 0 {
		h.parentCancel = parentCancel[0]
	}
	go h.forwardStatuses()
	go h.run()
	return h
}

func (h *supervisedHandle) Updates() <-chan DraftUpdate { return h.underlying.Updates() }
func (h *supervisedHandle) ExecutionStatus() ExecutionStatus {
	h.statusMu.RLock()
	defer h.statusMu.RUnlock()
	return h.latest
}
func (h *supervisedHandle) Result() (Result, error) {
	<-h.done
	h.resultMu.RLock()
	defer h.resultMu.RUnlock()
	return h.result, h.err
}
func (h *supervisedHandle) ConfirmedResult() (Result, error) {
	<-h.actualDone
	h.resultMu.RLock()
	defer h.resultMu.RUnlock()
	return h.actualResult, h.actualErr
}
func (h *supervisedHandle) Cancel() {
	if h.parentCancel != nil {
		h.parentCancel()
	}
	select {
	case h.stopCh <- "user_canceled":
	default:
	}
	h.underlying.Cancel()
}

func (h *supervisedHandle) emit(status ExecutionStatus) {
	h.statusMu.Lock()
	h.latest = status
	h.statusMu.Unlock()
	select {
	case h.statusCh <- status:
	default:
	}
}

func (h *supervisedHandle) forwardStatuses() {
	for status := range h.statusCh {
		if h.sink != nil {
			h.sink(h.task, status)
		}
	}
}

func (h *supervisedHandle) finish(result Result, err error) {
	h.finishOnce.Do(func() {
		h.resultMu.Lock()
		h.result, h.err = result, err
		h.resultMu.Unlock()
		close(h.done)
	})
}

func resetWatchdogTimer(timer *time.Timer, next time.Time) <-chan time.Time {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	if next.IsZero() {
		return nil
	}
	delay := time.Until(next)
	if delay < 0 {
		delay = 0
	}
	timer.Reset(delay)
	return timer.C
}

func (h *supervisedHandle) run() {
	defer close(h.statusCh)
	defer func() {
		if h.parentCancel != nil {
			h.parentCancel()
		}
	}()
	resultCh := make(chan supervisedResult, 1)
	go func() {
		result, err := h.underlying.Result()
		resultCh <- supervisedResult{result: result, err: err}
	}()
	events := ExecutionEventsOf(h.underlying)
	parentDone := h.parentCtx.Done()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	timerCh := resetWatchdogTimer(timer, h.watchdog.NextCheck())
	h.emit(h.watchdog.Snapshot(time.Now()))
	for {
		select {
		case event, open := <-events:
			if !open {
				events = nil
				continue
			}
			h.watchdog.Observe(event)
			h.emit(h.watchdog.Snapshot(time.Now()))
			timerCh = resetWatchdogTimer(timer, h.watchdog.NextCheck())
		case <-parentDone:
			reason := "user_canceled"
			if errors.Is(h.parentCtx.Err(), context.DeadlineExceeded) {
				reason = "hard_deadline"
			}
			h.watchdog.RequestStop(reason, time.Now())
			h.underlying.Cancel()
			h.emit(h.watchdog.Snapshot(time.Now()))
			parentDone = nil
			timerCh = resetWatchdogTimer(timer, h.watchdog.NextCheck())
		case reason := <-h.stopCh:
			h.watchdog.RequestStop(reason, time.Now())
			h.emit(h.watchdog.Snapshot(time.Now()))
			timerCh = resetWatchdogTimer(timer, h.watchdog.NextCheck())
		case <-timerCh:
			before := h.watchdog.Snapshot(time.Now()).State
			status := h.watchdog.Check(time.Now())
			h.emit(status)
			if status.State == ExecutionCancelPending && before != ExecutionCancelPending {
				h.underlying.Cancel()
			}
			if status.State == ExecutionCancelUnconfirmed {
				h.finish(Result{}, fmt.Errorf("%w: attempt %s reason %s", ErrCancelUnconfirmed, h.task.AttemptID, status.StopReason))
			}
			timerCh = resetWatchdogTimer(timer, h.watchdog.NextCheck())
		case result := <-resultCh:
			h.resultMu.Lock()
			h.actualResult, h.actualErr = result.result, result.err
			h.resultMu.Unlock()
			close(h.actualDone)
			now := time.Now()
			state := h.watchdog.Snapshot(now).State
			if result.err != nil {
				if errors.Is(result.err, ErrCancelUnconfirmed) {
					h.watchdog.MarkCancelUnconfirmed()
					h.emit(h.watchdog.Snapshot(now))
					h.finish(Result{}, result.err)
					return
				}
				if state == ExecutionCancelPending || state == ExecutionCancelUnconfirmed {
					h.watchdog.ConfirmStopped()
					h.emit(h.watchdog.Snapshot(now))
				} else if !now.Before(h.watchdog.hardDeadline) {
					h.watchdog.Complete(now)
					h.emit(h.watchdog.Snapshot(now))
					h.finish(Result{}, fmt.Errorf("%w: attempt %s", ErrExecutionLate, h.task.AttemptID))
					return
				}
				h.finish(Result{}, result.err)
				return
			}
			if h.watchdog.Complete(now) {
				h.emit(h.watchdog.Snapshot(now))
				h.finish(result.result, nil)
				return
			}
			h.emit(h.watchdog.Snapshot(now))
			h.finish(Result{}, fmt.Errorf("%w: attempt %s", ErrExecutionLate, h.task.AttemptID))
			return
		}
	}
}
