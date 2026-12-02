package kimi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

type canceledWSLTransport struct {
	started chan struct{}
}

func (e *canceledWSLTransport) Exec(ctx context.Context, _, _ []string, _, _ string) (string, int, error) {
	close(e.started)
	<-ctx.Done()
	// The host transport has exited. There is no receipt from the job inside WSL.
	return "", -1, ctx.Err()
}

func TestCanceledWSLTransportDoesNotConfirmGuestExit(t *testing.T) {
	ex := &canceledWSLTransport{started: make(chan struct{})}
	adapter := New(Config{KimiPath: "/bin/kimi", WSLDistro: "qa", WSLHome: "/home/qa", Execer: ex})
	policy := agent.DefaultWatchdogPolicy()
	policy.StopConfirm = 20 * time.Millisecond
	sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
	t.Cleanup(sup.Shutdown)
	if err := sup.Register(adapter); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h, err := sup.Submit(ctx, agent.Profile{Adapter: adapter.Name()}, agent.Task{TaskID: "wsl-stop", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ex.started:
	case <-ctx.Done():
		t.Fatal("WSL transport did not start")
	}
	h.Cancel()
	_, err = h.Result()
	if !errors.Is(err, agent.ErrCancelUnconfirmed) && h.(agent.ExecutionStatusHandle).ExecutionStatus().State != agent.ExecutionCancelUnconfirmed {
		t.Fatalf("host cancellation has no guest stop receipt: result error=%v status=%+v", err, h.(agent.ExecutionStatusHandle).ExecutionStatus())
	}
}

type capturedTranscript struct {
	fakeExecer
	stdout string
}

func (e *capturedTranscript) ExecStreaming(_ context.Context, _, _ []string, _, _ string, emit func(StreamOutput)) (ProcessResult, error) {
	for _, line := range strings.Split(strings.TrimSpace(e.stdout), "\n") {
		emit(StreamOutput{Stream: "stdout", Line: line})
	}
	return ProcessResult{Stdout: e.stdout}, nil
}

func TestCaptured272ToolResultCountsAsProgress(t *testing.T) {
	ex := &capturedTranscript{stdout: readFixture(t, "stream-tool-2.7.2.jsonl")}
	s, err := newTestAdapter(ex).Boot(context.Background(), agent.Profile{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h, err := s.Run(context.Background(), agent.Task{TaskID: "capture", Kind: agent.KindGenerate})
	if err != nil {
		t.Fatal(err)
	}
	completed := 0
	for ev := range agent.ExecutionEventsOf(h) {
		if ev.ToolCallID == "qa_call_1" && ev.Kind == agent.ExecutionProgress && ev.Name == "tool_finished" {
			completed++
		}
	}
	if _, err := h.Result(); err != nil {
		t.Fatal(err)
	}
	if completed != 1 {
		t.Fatalf("one completed tool in the 2.7.2 transcript produced %d completion events", completed)
	}
}

// The child stays alive until the parent has observed stdout closing.
func TestKimiClosedStdoutChild(t *testing.T) {
	release := os.Getenv("MOSAIC_TEST_KIMI_EOF_RELEASE")
	if release == "" {
		return
	}
	_ = os.Stdout.Close()
	_, _ = os.Stderr.WriteString("stdout-closed\n")
	for {
		if _, err := os.Stat(release); err == nil {
			os.Exit(7)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestObserveClosedStdoutBeforeProcessExit(t *testing.T) {
	dir := t.TempDir()
	release := filepath.Join(dir, "release")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	closed, ready, done := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	var result ProcessResult
	var execErr error
	go func() {
		defer close(done)
		result, execErr = (&processExecer{}).ExecStreaming(ctx,
			[]string{os.Args[0], "-test.run=^TestKimiClosedStdoutChild$"},
			append(os.Environ(), "MOSAIC_TEST_KIMI_EOF_RELEASE="+release), dir, "",
			func(o StreamOutput) {
				if o.Stream == "stdout" && o.EOF {
					select {
					case closed <- struct{}{}:
					default:
					}
				}
				if o.Stream == "stderr" && o.Line == "stdout-closed" {
					ready <- struct{}{}
				}
			})
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("child did not signal readiness")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("stdout closed while child was running, but EOF was not reported")
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	<-done
	if execErr != nil || result.ExitCode != 7 {
		t.Fatalf("exit=%d error=%v", result.ExitCode, execErr)
	}
}
