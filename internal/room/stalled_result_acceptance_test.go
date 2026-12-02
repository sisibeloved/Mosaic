package room

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/protocol"
)

type stalledJob struct {
	events chan agent.ExecutionEvent
	result chan agent.Result
}

func (j *stalledJob) Name() string { return "stall-probe" }
func (j *stalledJob) Capabilities() agent.Capabilities {
	return agent.Capabilities{TaskRuns: true}
}
func (j *stalledJob) Boot(context.Context, agent.Profile) (agent.Session, error) {
	return &stalledSession{job: j}, nil
}
func (j *stalledJob) ExecutionEvents() <-chan agent.ExecutionEvent { return j.events }
func (j *stalledJob) Updates() <-chan agent.DraftUpdate            { return nil }
func (j *stalledJob) Cancel()                                      {}
func (j *stalledJob) Result() (agent.Result, error)                { return <-j.result, nil }

type stalledSession struct{ job *stalledJob }

func (s *stalledSession) Run(_ context.Context, task agent.Task) (agent.Handle, error) {
	s.job.events <- agent.ExecutionEvent{
		RunID: task.RoomID, AttemptID: task.AttemptID, CallID: "1", Kind: agent.ExecutionStage,
		Name: "model_call", Sequence: 1, PhaseEvidence: true, ObservedAt: time.Now(),
	}
	return s.job, nil
}
func (*stalledSession) Close()        {}
func (*stalledSession) Cancel(string) {}

// The watchdog, rather than the user or the hard deadline, revokes this
// attempt. A late success still has several seconds of wall-clock budget.
func TestStalledRunCannotPublishAfterStopConfirmationExpires(t *testing.T) {
	mem := NewMemStore()
	eng := m41Engine(t, mem)
	policy := agent.DefaultWatchdogPolicy()
	policy.FirstResponse = 20 * time.Millisecond
	policy.Grace = 15 * time.Millisecond
	policy.StopConfirm = 20 * time.Millisecond
	unconfirmed := make(chan struct{})
	var once sync.Once
	sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy), agent.WithExecutionStatusSink(func(_ agent.Task, s agent.ExecutionStatus) {
		if s.State == agent.ExecutionCancelUnconfirmed {
			once.Do(func() { close(unconfirmed) })
		}
	}))
	t.Cleanup(sup.Shutdown)
	job := &stalledJob{events: make(chan agent.ExecutionEvent, 1), result: make(chan agent.Result, 1)}
	if err := sup.Register(job); err != nil {
		t.Fatal(err)
	}
	eng.cfg.Agents = sup
	eng.SetSeats([]AgentSeat{{ParticipantID: "par_job", Profile: agent.Profile{ProfileID: "probe", Adapter: job.Name()}}})
	eng.cfg.RunTimeoutFunc = func() time.Duration { return 5 * time.Second }
	const roomID = "room_stall"
	req := protocol.RunRequestedPayload{RunID: "run_stall", Assignee: "par_job", Requester: "par_owner", Instruction: "test"}
	_, err := mem.AppendEvents(context.Background(), []protocol.Envelope{
		{RoomID: roomID, Type: protocol.EventRoomCreated, EventID: "created", Payload: []byte("{}")},
		{RoomID: roomID, Type: protocol.EventRunRequested, EventID: "requested", Payload: mustJSON(req)},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng.LaunchRun(roomID, req)
	select {
	case <-unconfirmed:
	case <-time.After(2 * time.Second):
		job.result <- agent.Result{}
		t.Fatal("phase stall did not reach cancel_unconfirmed")
	}
	job.result <- agent.Result{Block: agent.BlockPublicDraft, Data: map[string]any{"body": "late after stall", "declared_relations": []any{}}}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		history := runEvents(t, mem, roomID)
		for _, ev := range history {
			if ev.Envelope.Type == protocol.EventMessagePosted {
				t.Fatal("a stopped attempt regained publication rights when its result arrived")
			}
		}
		for _, r := range RunsOf(history) {
			if r.RunID == req.RunID && r.Late && r.ResultBody == "late after stall" {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no durable audit of the late result")
}
