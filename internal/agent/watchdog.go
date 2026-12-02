package agent

import (
	"strconv"
	"time"
)

type ExecutionState string

const (
	ExecutionRunning           ExecutionState = "running"
	ExecutionDelayed           ExecutionState = "delayed"
	ExecutionSuspectedStalled  ExecutionState = "suspected_stalled"
	ExecutionCancelPending     ExecutionState = "cancel_pending"
	ExecutionCancelUnconfirmed ExecutionState = "cancel_unconfirmed"
	ExecutionCompleted         ExecutionState = "completed"
	ExecutionStopped           ExecutionState = "stopped"
	ExecutionLateResult        ExecutionState = "late_result"
)

const (
	PhaseModelFirstResponse = "model_first_response"
	PhaseModelStream        = "model_stream"
	PhaseTool               = "tool"
	PhaseUnobserved         = "unobserved"
)

type WatchdogPolicy struct {
	SoftTarget    time.Duration
	SoftExtension time.Duration
	FirstResponse time.Duration
	StreamSilence time.Duration
	Tool          time.Duration
	Grace         time.Duration
	StopConfirm   time.Duration
}

func DefaultWatchdogPolicy() WatchdogPolicy {
	return WatchdogPolicy{
		SoftTarget: 180 * time.Second, SoftExtension: 120 * time.Second,
		FirstResponse: 150 * time.Second, StreamSilence: 40 * time.Second,
		Tool: 180 * time.Second, Grace: 20 * time.Second, StopConfirm: 10 * time.Second,
	}
}

type ExecutionStatus struct {
	RunID              string         `json:"run_id"`
	AttemptID          string         `json:"attempt_id"`
	State              ExecutionState `json:"state"`
	Phase              string         `json:"phase"`
	Observation        string         `json:"observation,omitempty"`
	SoftTarget         time.Time      `json:"soft_target"`
	HardDeadline       time.Time      `json:"hard_deadline"`
	BudgetSource       string         `json:"budget_source,omitempty"`
	LastActivityAt     time.Time      `json:"last_activity_at,omitempty"`
	LastProgressAt     time.Time      `json:"last_progress_at,omitempty"`
	LastHeartbeatAt    time.Time      `json:"last_heartbeat_at,omitempty"`
	WaitingSeconds     int64          `json:"waiting_seconds"`
	SoftRevisions      int            `json:"soft_revisions"`
	GraceUntil         time.Time      `json:"grace_until,omitempty"`
	CancelConfirmUntil time.Time      `json:"cancel_confirm_until,omitempty"`
	StopReason         string         `json:"stop_reason,omitempty"`
}

type toolWatch struct {
	lastEvent  time.Time
	suspected  bool
	graceUntil time.Time
}

type Watchdog struct {
	task               Task
	policy             WatchdogPolicy
	start              time.Time
	hardDeadline       time.Time
	softTarget         time.Time
	softRevisions      int
	state              ExecutionState
	phase              string
	currentCall        string
	lastEvent          time.Time
	lastActivity       time.Time
	lastProgress       time.Time
	lastHeartbeat      time.Time
	observation        string
	phaseObservable    bool
	tools              map[string]toolWatch
	seenSequence       map[string]struct{}
	seenProgress       map[string]struct{}
	graceUntil         time.Time
	cancelConfirmUntil time.Time
	stopReason         string
}

func NewWatchdog(task Task, policy WatchdogPolicy, start time.Time) *Watchdog {
	hard := task.Deadline
	if hard.IsZero() {
		hard = start.Add(DefaultRoomChatBudget)
	}
	soft := start.Add(policy.SoftTarget)
	if soft.After(hard) {
		soft = hard
	}
	return &Watchdog{
		task: task, policy: policy, start: start, hardDeadline: hard, softTarget: soft,
		state: ExecutionRunning, phase: PhaseModelFirstResponse, lastEvent: start,
		tools: map[string]toolWatch{}, seenSequence: map[string]struct{}{}, seenProgress: map[string]struct{}{},
	}
}

func (w *Watchdog) baseState(at time.Time) ExecutionState {
	if !at.Before(w.softTarget) {
		return ExecutionDelayed
	}
	return ExecutionRunning
}

func (w *Watchdog) phaseCheck() time.Time {
	check := w.hardDeadline
	if !w.phaseObservable || w.observation != "" {
		return check
	}
	if len(w.tools) == 0 {
		window := w.policy.FirstResponse
		if w.phase == PhaseModelStream {
			window = w.policy.StreamSilence
		}
		if candidate := w.lastEvent.Add(window); candidate.Before(check) {
			check = candidate
		}
	}
	for _, tool := range w.tools {
		candidate := tool.lastEvent.Add(w.policy.Tool)
		if tool.suspected {
			candidate = tool.graceUntil
		}
		if candidate.Before(check) {
			check = candidate
		}
	}
	return check
}

func (w *Watchdog) NextCheck() time.Time {
	if w.state == ExecutionCancelPending {
		return w.cancelConfirmUntil
	}
	if w.state == ExecutionCompleted || w.state == ExecutionStopped || w.state == ExecutionLateResult || w.state == ExecutionCancelUnconfirmed {
		return time.Time{}
	}
	if len(w.tools) > 0 {
		check := w.phaseCheck()
		if w.state == ExecutionRunning && w.softTarget.Before(check) {
			check = w.softTarget
		}
		return check
	}
	if w.state == ExecutionSuspectedStalled {
		return w.graceUntil
	}
	check := w.phaseCheck()
	if w.state == ExecutionRunning && w.softTarget.Before(check) {
		check = w.softTarget
	}
	return check
}

func (w *Watchdog) requestStop(reason string, at time.Time) {
	if w.state == ExecutionCancelPending || w.state == ExecutionCancelUnconfirmed || w.state == ExecutionLateResult || w.state == ExecutionCompleted || w.state == ExecutionStopped {
		return
	}
	w.state = ExecutionCancelPending
	w.stopReason = reason
	w.cancelConfirmUntil = at.Add(w.policy.StopConfirm)
	w.graceUntil = time.Time{}
}

func (w *Watchdog) RequestStop(reason string, at time.Time) { w.requestStop(reason, at) }

func (w *Watchdog) Check(at time.Time) ExecutionStatus {
	switch w.state {
	case ExecutionCompleted, ExecutionStopped, ExecutionLateResult, ExecutionCancelUnconfirmed:
		return w.Snapshot(at)
	case ExecutionCancelPending:
		if !at.Before(w.cancelConfirmUntil) {
			w.state = ExecutionCancelUnconfirmed
		}
		return w.Snapshot(at)
	}
	if !at.Before(w.hardDeadline) {
		w.requestStop("hard_deadline", at)
		return w.Snapshot(at)
	}
	if w.state == ExecutionRunning && !at.Before(w.softTarget) {
		w.state = ExecutionDelayed
	}
	if len(w.tools) > 0 {
		if !w.phaseObservable || w.observation != "" {
			return w.Snapshot(at)
		}
		suspected := false
		earliest := time.Time{}
		for id, tool := range w.tools {
			if !tool.suspected {
				check := tool.lastEvent.Add(w.policy.Tool)
				if !at.Before(check) {
					tool.suspected = true
					tool.graceUntil = check.Add(w.policy.Grace)
					if tool.graceUntil.After(w.hardDeadline) {
						tool.graceUntil = w.hardDeadline
					}
				}
			}
			if tool.suspected {
				w.tools[id] = tool
				if !at.Before(tool.graceUntil) {
					w.requestStop("stalled", at)
					return w.Snapshot(at)
				}
				suspected = true
				if earliest.IsZero() || tool.graceUntil.Before(earliest) {
					earliest = tool.graceUntil
				}
			}
		}
		if suspected {
			w.state = ExecutionSuspectedStalled
			w.graceUntil = earliest
		} else if w.state == ExecutionSuspectedStalled {
			w.state = w.baseState(at)
			w.graceUntil = time.Time{}
		}
		return w.Snapshot(at)
	}
	if w.state == ExecutionSuspectedStalled {
		if !at.Before(w.graceUntil) {
			w.requestStop("stalled", at)
		}
		return w.Snapshot(at)
	}
	if check := w.phaseCheck(); !at.Before(check) {
		w.state = ExecutionSuspectedStalled
		w.graceUntil = check.Add(w.policy.Grace)
		if w.graceUntil.After(w.hardDeadline) {
			w.graceUntil = w.hardDeadline
		}
	}
	return w.Snapshot(at)
}

func (w *Watchdog) recoverModel(at time.Time) {
	if len(w.tools) > 0 {
		return
	}
	if w.state == ExecutionSuspectedStalled {
		w.state = w.baseState(at)
		w.graceUntil = time.Time{}
	}
}

func (w *Watchdog) recoverTool(id string, at time.Time) {
	if tool, ok := w.tools[id]; ok {
		tool.suspected = false
		tool.graceUntil = time.Time{}
		w.tools[id] = tool
	}
	if w.state != ExecutionSuspectedStalled {
		return
	}
	for _, tool := range w.tools {
		if tool.suspected {
			return
		}
	}
	w.state = w.baseState(at)
	w.graceUntil = time.Time{}
}

func (w *Watchdog) reviseSoft(at time.Time) {
	candidate := at.Add(w.policy.SoftExtension)
	if candidate.After(w.hardDeadline) {
		candidate = w.hardDeadline
	}
	if candidate.After(w.softTarget) {
		w.softTarget = candidate
		w.softRevisions++
		if w.state == ExecutionDelayed && at.Before(w.softTarget) {
			w.state = ExecutionRunning
		}
	}
}

func eventKey(parts ...string) string {
	key := ""
	for _, part := range parts {
		key += strconv.Itoa(len(part)) + ":" + part
	}
	return key
}

func newerCallID(candidate, current string) bool {
	if current == "" {
		return candidate != ""
	}
	if candidate == "" || candidate == current {
		return false
	}
	a, aerr := strconv.Atoi(candidate)
	b, berr := strconv.Atoi(current)
	if aerr == nil && berr == nil {
		return a > b
	}
	return candidate > current
}

func (w *Watchdog) Observe(event ExecutionEvent) {
	if event.RunID != "" && w.task.RoomID != "" && event.RunID != w.task.RoomID {
		return
	}
	if event.AttemptID != "" && w.task.AttemptID != "" && event.AttemptID != w.task.AttemptID {
		return
	}
	at := event.ObservedAt
	if event.Sequence > 0 {
		key := eventKey(event.AttemptID, event.CallID, event.ToolCallID, strconv.FormatUint(event.Sequence, 10))
		if _, seen := w.seenSequence[key]; seen {
			return
		}
		w.seenSequence[key] = struct{}{}
	}
	if event.Kind == ExecutionHeartbeat {
		w.lastHeartbeat = at
		return
	}
	if event.Kind == ExecutionObservation {
		w.observation = event.Name
		return
	}
	if (event.Kind == ExecutionActivity || event.Kind == ExecutionProgress || event.Kind == ExecutionStage) && event.Fingerprint != "" {
		key := eventKey(event.AttemptID, event.CallID, event.ToolCallID, string(event.Kind), event.Name, event.Fingerprint)
		if _, seen := w.seenProgress[key]; seen {
			return
		}
		w.seenProgress[key] = struct{}{}
	}
	if event.Kind == ExecutionStage && event.Name == "model_call" {
		if !event.PhaseEvidence || (w.currentCall == event.CallID && w.currentCall != "") || !newerCallID(event.CallID, w.currentCall) {
			return
		}
		w.phaseObservable = true
		w.currentCall = event.CallID
		w.phase = PhaseModelFirstResponse
		w.lastEvent = at
		w.tools = map[string]toolWatch{}
		w.recoverModel(at)
		return
	}
	if event.ToolCallID != "" {
		if w.currentCall != "" && event.CallID != "" && event.CallID != w.currentCall {
			return
		}
		if w.currentCall == "" {
			w.currentCall = event.CallID
		}
		tool, ok := w.tools[event.ToolCallID]
		if !ok {
			if event.Kind != ExecutionProgress || event.Name != "tool_started" {
				return
			}
			tool = toolWatch{lastEvent: at}
			w.tools[event.ToolCallID] = tool
			w.phaseObservable = event.PhaseEvidence
			w.phase = PhaseUnobserved
			if event.PhaseEvidence {
				w.phase = PhaseTool
			}
			w.recoverTool(event.ToolCallID, at)
			return
		}
		switch {
		case event.Kind == ExecutionActivity:
			w.phaseObservable = event.PhaseEvidence
			tool.lastEvent = at
			w.tools[event.ToolCallID] = tool
			w.lastActivity = at
			w.recoverTool(event.ToolCallID, at)
		case event.Kind == ExecutionProgress && event.Name == "tool_finished":
			w.phaseObservable = event.PhaseEvidence
			delete(w.tools, event.ToolCallID)
			w.lastProgress = at
			w.lastEvent = at
			w.phase = PhaseUnobserved
			if event.PhaseEvidence {
				w.phase = PhaseModelFirstResponse
			}
			w.reviseSoft(at)
			w.recoverTool(event.ToolCallID, at)
		case event.Kind == ExecutionProgress:
			w.phaseObservable = event.PhaseEvidence
			tool.lastEvent = at
			w.tools[event.ToolCallID] = tool
			w.lastProgress = at
			w.reviseSoft(at)
			w.recoverTool(event.ToolCallID, at)
		}
		return
	}
	if event.Kind == ExecutionActivity {
		if w.currentCall != "" && event.CallID != "" && event.CallID != w.currentCall {
			return
		}
		if w.currentCall == "" {
			w.currentCall = event.CallID
		}
		w.phaseObservable = event.PhaseEvidence
		w.phase = PhaseUnobserved
		if event.PhaseEvidence {
			w.phase = PhaseModelStream
		}
		w.lastEvent = at
		w.lastActivity = at
		w.recoverModel(at)
		return
	}
	if event.Kind == ExecutionProgress {
		w.phaseObservable = event.PhaseEvidence
		w.phase = PhaseUnobserved
		w.lastEvent = at
		w.lastProgress = at
		w.reviseSoft(at)
		w.recoverModel(at)
	}
}

func (w *Watchdog) Complete(at time.Time) bool {
	if w.state == ExecutionCancelPending || w.state == ExecutionCancelUnconfirmed || !at.Before(w.hardDeadline) {
		w.state = ExecutionLateResult
		return false
	}
	if w.state == ExecutionLateResult || w.state == ExecutionStopped {
		return false
	}
	w.state = ExecutionCompleted
	return true
}

func (w *Watchdog) MarkCancelUnconfirmed() {
	if w.state == ExecutionCancelPending {
		w.state = ExecutionCancelUnconfirmed
	}
}

func (w *Watchdog) ConfirmStopped() {
	if w.state == ExecutionCancelPending || w.state == ExecutionCancelUnconfirmed {
		w.state = ExecutionStopped
	}
}

func (w *Watchdog) Snapshot(at time.Time) ExecutionStatus {
	waiting := at.Sub(w.lastEvent)
	if waiting < 0 {
		waiting = 0
	}
	return ExecutionStatus{
		RunID: w.task.RoomID, AttemptID: w.task.AttemptID, State: w.state, Phase: w.phase,
		Observation: w.observation, SoftTarget: w.softTarget, HardDeadline: w.hardDeadline,
		BudgetSource: w.task.BudgetSource, LastActivityAt: w.lastActivity, LastProgressAt: w.lastProgress,
		LastHeartbeatAt: w.lastHeartbeat, WaitingSeconds: int64(waiting / time.Second), SoftRevisions: w.softRevisions,
		GraceUntil: w.graceUntil, CancelConfirmUntil: w.cancelConfirmUntil, StopReason: w.stopReason,
	}
}
