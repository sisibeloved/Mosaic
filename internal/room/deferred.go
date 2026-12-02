package room

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attention"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

type generationAttempt struct {
	id     string
	budget agent.Task
}

type generationOutcome struct {
	draft agent.Result
	ok    bool
	err   error
}

type deferredPublishOptions struct {
	attemptID      string
	path           string
	scenario       string
	hardDeadline   time.Time
	profile        agent.Profile
	participantID  string
	allowNewRounds bool
	deferred       bool
}

func (e *Engine) publicationRejectReason(events []StoredEvent, roundID string, epoch int64, option deferredPublishOptions) string {
	if e.lifecycle.Err() != nil {
		return "engine_closed"
	}
	if !option.hardDeadline.IsZero() && !time.Now().Before(option.hardDeadline) {
		return "hard_deadline"
	}
	if option.attemptID != "" {
		for _, run := range RunsOf(events) {
			if run.RunID == option.attemptID && run.Status != "requested" && run.Status != "running" {
				return "attempt_" + run.Status
			}
		}
	}
	if option.profile.ProfileID != "" {
		seat := e.seatOf(option.participantID)
		if seat == nil || seat.Profile.ProfileID != option.profile.ProfileID || seat.Profile.Adapter != option.profile.Adapter {
			return "seat_changed"
		}
	}
	openedSeq := roundOpenedSeq(events, roundID)
	if roomPaused(events) || (openedSeq > 0 && pausedAfter(events, openedSeq)) {
		return "room_paused"
	}
	if !option.allowNewRounds && countRounds(events) > epoch {
		return "round_expired"
	}
	return ""
}

type deferredSpeech struct {
	roomID, roundID, attemptID string
	stimulus                   protocol.Envelope
	sel                        attention.Selection
	grantEnv                   protocol.Envelope
	grantID                    string
	epoch                      int64
	profile                    agent.Profile
	budget                     agent.Task
	policy                     chatGrantPolicy
	ropScenario                string
	results                    <-chan generationOutcome
	cancel                     context.CancelFunc
}

func deferredSeatKey(roomID, participantID string) string { return roomID + "\x00" + participantID }

func (e *Engine) deferredBusy(roomID, participantID string) bool {
	e.deferredMu.Lock()
	defer e.deferredMu.Unlock()
	_, ok := e.deferredSeats[deferredSeatKey(roomID, participantID)]
	return ok
}

func (e *Engine) availableSpeechSeats(roomID string, seats []AgentSeat) []AgentSeat {
	out := seats[:0:0]
	for _, seat := range seats {
		if !e.deferredBusy(roomID, seat.ParticipantID) {
			out = append(out, seat)
		}
	}
	return out
}

func (e *Engine) registerDeferredSpeech(ctx context.Context, speech *deferredSpeech) error {
	e.deferredMu.Lock()
	if e.deferredSeats == nil {
		e.deferredSeats = map[string]string{}
	}
	if e.deferred == nil {
		e.deferred = map[string]*deferredSpeech{}
	}
	seatKey := deferredSeatKey(speech.roomID, speech.sel.ParticipantID)
	if _, occupied := e.deferredSeats[seatKey]; occupied {
		e.deferredMu.Unlock()
		return fmt.Errorf("seat already has a deferred attempt")
	}
	e.deferredSeats[seatKey] = speech.attemptID
	e.deferred[speech.attemptID] = speech
	e.deferredMu.Unlock()

	metadata := map[string]any{
		"speech_deferred": true, "attempt_id": speech.attemptID,
		"original_message_id": speech.stimulus.EventID, "round_id": speech.roundID, "grant_id": speech.grantID,
		"hard_deadline": speech.budget.Deadline.UTC().Format(time.RFC3339Nano), "budget_source": speech.budget.BudgetSource,
	}
	if speech.stimulus.ThreadID != nil {
		metadata["thread_id"] = *speech.stimulus.ThreadID
	}
	requested := e.newEnv(speech.roomID, protocol.EventRunRequested,
		protocol.Actor{ParticipantID: "system", Kind: "system"}, speech.stimulus.EventID, speech.roundID,
		protocol.RunRequestedPayload{
			RunID: speech.attemptID, Assignee: speech.sel.ParticipantID,
			Instruction: "群聊发言让位后后台续跑；完成后引用原消息 " + speech.stimulus.EventID + " 补充",
			Requester:   speech.stimulus.Actor.ParticipantID,
		})
	requested.ThreadID = speech.stimulus.ThreadID
	requested.Metadata = metadata
	if _, err := e.append(ctx, requested); err != nil {
		e.unregisterDeferredSpeech(speech)
		return err
	}
	started := e.newEnv(speech.roomID, protocol.EventRunStarted,
		protocol.Actor{ParticipantID: "system", Kind: "system"}, requested.EventID, speech.roundID,
		protocol.RunStartedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID})
	started.ThreadID = speech.stimulus.ThreadID
	started.Metadata = metadata
	if _, err := e.append(ctx, started); err != nil {
		e.unregisterDeferredSpeech(speech)
		return err
	}
	e.runsMu.Lock()
	if e.runsRuns == nil {
		e.runsRuns = map[string]*runState{}
	}
	e.runsRuns[speech.attemptID] = &runState{cancel: speech.cancel}
	e.runsMu.Unlock()
	if speech.grantID != "" {
		e.revoke(ctx, speech.roomID, speech.grantEnv.EventID, speech.grantID, speech.roundID, speech.stimulus, "speech_deferred", nil)
	}
	if e.cfg.OnDraft != nil {
		e.cfg.OnDraft(speech.roomID, speech.sel.ParticipantID, agent.DraftUpdate{Kind: "stage", Stage: "deferred"})
	}
	return nil
}

func (e *Engine) unregisterDeferredSpeech(speech *deferredSpeech) {
	e.deferredMu.Lock()
	delete(e.deferred, speech.attemptID)
	delete(e.deferredSeats, deferredSeatKey(speech.roomID, speech.sel.ParticipantID))
	e.deferredMu.Unlock()
	e.runsMu.Lock()
	delete(e.runsRuns, speech.attemptID)
	e.runsMu.Unlock()
}

func (e *Engine) waitDeferredSpeech(speech *deferredSpeech) {
	outcome := <-speech.results
	speech.cancel()
	defer e.unregisterDeferredSpeech(speech)
	if e.lifecycle.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if speech.ropScenario != "" {
		e.finishDeferredROP(ctx, speech, outcome)
		return
	}
	_, terminal := deferredRunStatus(ctx, e, speech.roomID, speech.attemptID)
	body, _, _ := agent.PublishGate(strOf(outcome.draft.Data["body"]), outcome.draft.Data["declared_relations"])
	if terminal == "canceled" || terminal == "unknown" {
		if outcome.ok && strings.TrimSpace(body) != "" {
			e.appendRunTerminal(ctx, speech.roomID, protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID},
				protocol.EventRunCompleted, mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Late: true, Body: truncateStr(body, 8000)}))
		}
		return
	}
	if !outcome.ok {
		e.appendRunTerminal(ctx, speech.roomID, protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID},
			protocol.EventRunFailed, mustJSON(protocol.RunFailedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Error: "后台发言生成失败或已停止"}))
		return
	}
	resultEventID, published := e.publishDeferredSpeech(ctx, speech, outcome.draft)
	if published {
		e.appendRunTerminal(ctx, speech.roomID, protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID},
			protocol.EventRunCompleted, mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, ResultEventID: resultEventID}))
		e.scheduleReaction(speech.roomID)
		return
	}
	if terminal == "" || terminal == "requested" || terminal == "running" {
		e.appendRunTerminal(ctx, speech.roomID, protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID},
			protocol.EventRunCanceled, mustJSON(protocol.RunCanceledPayload{RunID: speech.attemptID, Reason: "publish_fence_rejected"}))
	}
	e.appendRunTerminal(ctx, speech.roomID, protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID},
		protocol.EventRunCompleted, mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Late: true, Body: truncateStr(body, 8000)}))
}

func deferredRunStatus(ctx context.Context, e *Engine, roomID, runID string) (RunView, string) {
	events, err := e.roomHistory(ctx, roomID)
	if err != nil {
		return RunView{}, ""
	}
	for _, run := range RunsOf(events) {
		if run.RunID == runID {
			return run, run.Status
		}
	}
	return RunView{}, ""
}

func (e *Engine) publishDeferredSpeech(ctx context.Context, speech *deferredSpeech, draft agent.Result, extra ...deferredPublishOptions) (string, bool) {
	options := deferredPublishOptions{
		attemptID: speech.attemptID, hardDeadline: speech.budget.Deadline, profile: speech.profile,
		participantID: speech.sel.ParticipantID, allowNewRounds: true, deferred: true,
	}
	fresh, err := e.roomHistory(ctx, speech.roomID)
	if err != nil {
		return "", false
	}
	if e.publicationRejectReason(fresh, speech.roundID, countRounds(fresh), options) != "" {
		return "", false
	}
	seat := e.seatOf(speech.sel.ParticipantID)
	if seat == nil || seat.Profile.ProfileID != speech.profile.ProfileID || seat.Profile.Adapter != speech.profile.Adapter {
		return "", false
	}
	if speech.stimulus.ThreadID != nil && *speech.stimulus.ThreadID != "" {
		switch ThreadStateOf(envelopesOfStored(fresh), *speech.stimulus.ThreadID) {
		case ThreadPaused, ThreadClosed, ThreadMerged:
			return "", false
		}
	}
	if roomPaused(fresh) {
		return "", false
	}
	version, err := e.cfg.Store.RoomVersion(ctx, speech.roomID)
	if err != nil {
		return "", false
	}
	epoch := countRounds(fresh)
	grantEnv, grantID, ok := e.issueGrant(ctx, speech.roomID, speech.roundID, speech.sel, epoch,
		speech.grantEnv.EventID, speech.policy, version)
	if !ok {
		return "", false
	}
	if draft.Data == nil {
		draft.Data = map[string]any{}
	}
	draft.Data["reply_to"] = speech.stimulus.EventID
	if len(extra) > 0 {
		options.path, options.scenario = extra[0].path, extra[0].scenario
	}
	outcome := e.publishMessage(ctx, speech.roomID, speech.roundID, speech.stimulus, speech.sel, grantEnv, grantID, draft, epoch, options)
	if outcome != revealPublished {
		return "", false
	}
	fresh, err = e.roomHistory(ctx, speech.roomID)
	if err != nil {
		return "", true
	}
	for i := len(fresh) - 1; i >= 0; i-- {
		event := fresh[i].Envelope
		if event.Type == protocol.EventMessagePosted && event.Metadata["deferred_attempt_id"] == speech.attemptID {
			return event.EventID, true
		}
	}
	return "", true
}

func (e *Engine) cancelDeferredSpeechForRoom(roomID, reason string) {
	e.deferredMu.Lock()
	all := make([]*deferredSpeech, 0)
	for _, speech := range e.deferred {
		if speech.roomID == roomID {
			all = append(all, speech)
		}
	}
	e.deferredMu.Unlock()
	for _, speech := range all {
		_, status := deferredRunStatus(context.Background(), e, roomID, speech.attemptID)
		if status == "running" || status == "requested" {
			e.appendRunTerminal(context.Background(), roomID,
				protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID}, protocol.EventRunCanceled,
				mustJSON(protocol.RunCanceledPayload{RunID: speech.attemptID, Reason: reason}))
		}
		speech.cancel()
	}
}
