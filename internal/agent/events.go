package agent

import "time"

type ExecutionEventKind string

const (
	ExecutionHeartbeat   ExecutionEventKind = "heartbeat"
	ExecutionActivity    ExecutionEventKind = "activity"
	ExecutionProgress    ExecutionEventKind = "progress"
	ExecutionObservation ExecutionEventKind = "observation"
	ExecutionStage       ExecutionEventKind = "stage"
)

// ExecutionEvent 是适配器到 Runtime 的内部元数据通道；正文只留在 Result，公共草稿不复用此通道。
type ExecutionEvent struct {
	RunID         string
	AttemptID     string
	CallID        string
	ToolCallID    string
	Kind          ExecutionEventKind
	Name          string
	Sequence      uint64
	Fingerprint   string
	PhaseEvidence bool
	ObservedAt    time.Time
}

type ExecutionEventHandle interface {
	ExecutionEvents() <-chan ExecutionEvent
}

func ExecutionEventsOf(h Handle) <-chan ExecutionEvent {
	if events, ok := h.(ExecutionEventHandle); ok {
		return events.ExecutionEvents()
	}
	ch := make(chan ExecutionEvent)
	close(ch)
	return ch
}
