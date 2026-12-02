package room

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attention"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

func (e *Engine) runROPWithDefer(ctx context.Context, roomID, roundID string, anchor protocol.Envelope,
	seat AgentSeat, scenario string, evalContext agent.Context) (published, silent int) {
	started := time.Now()
	if e.cfg.OnDraft != nil {
		e.cfg.OnDraft(roomID, seat.ParticipantID, agent.DraftUpdate{Kind: "stage", Stage: "reply_or_pass"})
	}
	runCtx, cancel := context.WithCancel(ctx)
	attemptID := e.cfg.NewID("run")
	budget := agent.PrepareTaskBudget(runCtx, agent.Task{Purpose: agent.PurposeRoomChat}, 0)
	results := make(chan generationOutcome, 1)
	go func() {
		res, err := e.runTask(runCtx, seat.Profile, seat.ParticipantID, agent.Task{
			TaskID: e.cfg.NewID("rop"), Kind: agent.KindReplyOrPass, ParticipantID: seat.ParticipantID,
			RoomID: roomID, Epoch: roundID, Purpose: agent.PurposeRoomChat, AttemptID: attemptID,
			Deadline: budget.Deadline, BudgetSource: budget.BudgetSource, Context: evalContext,
		})
		results <- generationOutcome{draft: res, ok: err == nil, err: err}
	}()
	policy := defaultChatPolicy()
	if e.cfg.SpeechWait > 0 {
		policy.SpeechWait = e.cfg.SpeechWait
	}
	timer := time.NewTimer(policy.SpeechWait)
	defer timer.Stop()
	finish := func(outcome generationOutcome) (int, int) {
		cancel()
		option := deferredPublishOptions{
			attemptID: attemptID, hardDeadline: budget.Deadline, profile: seat.Profile,
			participantID: seat.ParticipantID, allowNewRounds: true,
		}
		return e.finishROPResult(ctx, roomID, roundID, anchor, seat, scenario, outcome, msSince(started), option)
	}
	select {
	case outcome := <-results:
		return finish(outcome)
	case <-timer.C:
		select {
		case outcome := <-results:
			return finish(outcome)
		default:
		}
		speech := &deferredSpeech{
			roomID: roomID, roundID: roundID, attemptID: attemptID, stimulus: anchor,
			sel: attention.Selection{ParticipantID: seat.ParticipantID}, profile: seat.Profile,
			budget: budget, policy: policy, ropScenario: scenario, results: results, cancel: cancel,
		}
		if err := e.registerDeferredSpeech(ctx, speech); err != nil {
			cancel()
			e.seatStatus(roomID, seat.ParticipantID, "rop_failed", err.Error())
			e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "failed", msSince(started))
			return 0, 1
		}
		e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "deferred", msSince(started))
		go e.waitDeferredSpeech(speech)
		return 0, 0
	}
}

func (e *Engine) finishROPResult(ctx context.Context, roomID, roundID string, anchor protocol.Envelope,
	seat AgentSeat, scenario string, outcome generationOutcome, ms int64, option deferredPublishOptions) (published, silent int) {
	if !outcome.ok {
		if ctx.Err() == nil {
			e.warn(roomID, "reply_or_pass 调用失败，该座按失败收口（不回退重跑）", "seat", seat.ParticipantID, "err", outcome.err)
			e.seatStatus(roomID, seat.ParticipantID, "rop_failed", fmt.Sprint(outcome.err))
			e.recordROPSilent(ctx, roomID, roundID, anchor, seat.ParticipantID, "reply_or_pass 调用失败，弃权（不回退）", scenario)
			e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "failed", ms)
		}
		return 0, 1
	}
	action, _ := outcome.draft.Data["action"].(string)
	switch action {
	case "speak":
		body, _ := outcome.draft.Data["body"].(string)
		clean, _, err := agent.PublishGate(body, outcome.draft.Data["declared_relations"])
		if err != nil || strings.TrimSpace(clean) == "" {
			e.seatStatus(roomID, seat.ParticipantID, "rop_failed", "speak 未过发布门")
			e.recordROPSilent(ctx, roomID, roundID, anchor, seat.ParticipantID, "reply_or_pass 结果不可发布，弃权", scenario)
			e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "failed", ms)
			return 0, 1
		}
		payload := map[string]any{"body": clean, "addressed_to": []string{}, "relations": []any{}}
		if refs := sanitizeDocRefs(outcome.draft.Data["refs"]); len(refs) > 0 {
			payload["refs"] = refs
		}
		env := e.newEnv(roomID, protocol.EventMessagePosted,
			protocol.Actor{ParticipantID: seat.ParticipantID, Kind: "agent"}, anchor.EventID, roundID, payload)
		env.Metadata = map[string]any{"path": "reply_or_pass", "scenario": scenario}
		e.commitMu.RLock()
		defer e.commitMu.RUnlock()
		published := false
		casCtx := ctx
		cancelCAS := context.CancelFunc(func() {})
		if !option.hardDeadline.IsZero() {
			casCtx, cancelCAS = context.WithDeadline(ctx, option.hardDeadline)
		}
		defer cancelCAS()
		for attempt := 0; attempt < 3; attempt++ {
			fresh, err := e.roomHistory(ctx, roomID)
			if err != nil {
				return 0, 1
			}
			if reason := e.publicationRejectReason(fresh, roundID, countRounds(fresh), option); reason != "" {
				e.recordROPSilent(ctx, roomID, roundID, anchor, seat.ParticipantID, "reply_or_pass 提交围栏拒绝："+reason, scenario)
				e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "failed", ms)
				return 0, 1
			}
			if _, err := e.appendCAS(casCtx, env, expectedVersionOf(fresh)); err == nil {
				published = true
				break
			} else if errors.Is(err, context.DeadlineExceeded) || (!option.hardDeadline.IsZero() && !time.Now().Before(option.hardDeadline)) {
				e.recordROPSilent(ctx, roomID, roundID, anchor, seat.ParticipantID, "reply_or_pass 提交围栏拒绝：hard_deadline", scenario)
				e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "failed", ms)
				return 0, 1
			} else if !errors.Is(err, ErrVersionConflict) {
				return 0, 1
			}
		}
		if !published {
			return 0, 1
		}
		e.recordROPIntent(ctx, roomID, roundID, anchor, seat.ParticipantID, "speak", rationaleOf(outcome.draft.Data), scenario)
		e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "published", ms)
		return 1, 0
	case "pass":
		e.recordROPSilent(ctx, roomID, roundID, anchor, seat.ParticipantID, rationaleOf(outcome.draft.Data), scenario)
		e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "passed", ms)
		return 0, 1
	default:
		e.seatStatus(roomID, seat.ParticipantID, "rop_failed", "结构非法")
		e.recordROPSilent(ctx, roomID, roundID, anchor, seat.ParticipantID, "reply_or_pass 结构非法，弃权", scenario)
		e.ropMetric(roomID, seat.ParticipantID, scenario, "reply_or_pass", "failed", ms)
		return 0, 1
	}
}

func (e *Engine) finishDeferredROP(ctx context.Context, speech *deferredSpeech, outcome generationOutcome) {
	_, terminal := deferredRunStatus(ctx, e, speech.roomID, speech.attemptID)
	req := protocol.RunRequestedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID}
	action, _ := outcome.draft.Data["action"].(string)
	body, _ := outcome.draft.Data["body"].(string)
	if terminal == "canceled" || terminal == "unknown" {
		if outcome.ok && action == "speak" && strings.TrimSpace(body) != "" {
			e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunCompleted,
				mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Late: true, Body: truncateStr(body, 8000)}))
		}
		return
	}
	if !outcome.ok {
		e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunFailed,
			mustJSON(protocol.RunFailedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Error: truncateStr(fmt.Sprint(outcome.err), 1000)}))
		return
	}
	switch action {
	case "pass":
		e.recordROPSilent(ctx, speech.roomID, speech.roundID, speech.stimulus, speech.sel.ParticipantID, rationaleOf(outcome.draft.Data), speech.ropScenario)
		e.ropMetric(speech.roomID, speech.sel.ParticipantID, speech.ropScenario, "reply_or_pass", "passed", 0)
		e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunCompleted,
			mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID}))
	case "speak":
		clean, _, err := agent.PublishGate(body, outcome.draft.Data["declared_relations"])
		if err != nil || strings.TrimSpace(clean) == "" {
			e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunFailed,
				mustJSON(protocol.RunFailedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Error: "speak 未过发布门"}))
			return
		}
		draft := agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{
			"body": clean, "declared_relations": []any{}, "addressed_to": []string{}, "relations": []any{},
		}}
		if refs := sanitizeDocRefs(outcome.draft.Data["refs"]); len(refs) > 0 {
			draft.Data["refs"] = refs
		}
		resultEventID, published := e.publishDeferredSpeech(ctx, speech, draft, deferredPublishOptions{path: "reply_or_pass", scenario: speech.ropScenario})
		if !published {
			if terminal == "" || terminal == "requested" || terminal == "running" {
				e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunCanceled,
					mustJSON(protocol.RunCanceledPayload{RunID: speech.attemptID, Reason: "publish_fence_rejected"}))
			}
			e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunCompleted,
				mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Late: true, Body: truncateStr(clean, 8000)}))
			return
		}
		e.recordROPIntent(ctx, speech.roomID, speech.roundID, speech.stimulus, speech.sel.ParticipantID, "speak", rationaleOf(outcome.draft.Data), speech.ropScenario)
		e.ropMetric(speech.roomID, speech.sel.ParticipantID, speech.ropScenario, "reply_or_pass", "published", 0)
		e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunCompleted,
			mustJSON(protocol.RunCompletedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, ResultEventID: resultEventID}))
		e.scheduleReaction(speech.roomID)
	default:
		e.appendRunTerminal(ctx, speech.roomID, req, protocol.EventRunFailed,
			mustJSON(protocol.RunFailedPayload{RunID: speech.attemptID, Assignee: speech.sel.ParticipantID, Error: "reply_or_pass 结构非法"}))
	}
}
