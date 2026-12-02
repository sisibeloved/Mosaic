package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/kimi"
	missionrun "github.com/sisibeloved/Mosaic/internal/run"
)

type wslUnknownTransport struct{ entered chan struct{} }

func (p *wslUnknownTransport) Exec(ctx context.Context, _, _ []string, _, _ string) (string, int, error) {
	close(p.entered)
	<-ctx.Done()
	return "", -1, ctx.Err()
}

func TestSupervisorExecutorPreservesWSLUnknown(t *testing.T) {
	policy := agent.DefaultWatchdogPolicy()
	policy.StopConfirm = 30 * time.Millisecond
	sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
	t.Cleanup(sup.Shutdown)
	probe := &wslUnknownTransport{entered: make(chan struct{})}
	adapter := kimi.New(kimi.Config{WSLDistro: "qa", KimiPath: "/bin/kimi", Execer: probe})
	if err := sup.RegisterFor("ag_qa", adapter); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := (supervisorExecutor{supervisor: sup}).Submit(ctx, missionrun.ExecutionInput{
			RunID: "run_qa", AgentID: "ag_qa", MissionID: "mi_qa", AttemptID: "run_qa:1",
			HardDeadline: time.Now().Add(10 * time.Second),
		})
		result <- err
	}()
	select {
	case <-probe.entered:
	case <-time.After(time.Second):
		t.Fatal("WSL transport 未启动")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, missionrun.ErrExecutionUnconfirmed) {
			t.Fatalf("WSL 未知不得包装为已停止: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("适配器未返回未知结果")
	}
}
