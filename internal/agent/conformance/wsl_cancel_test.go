package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/claude"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/codex"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/minimax"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/zcode"
)

// The Windows launcher stops on cancellation. It has no receipt from
// the guest process. The small adapters below match the CLI exec ports.
type wslExitProbe struct{ started chan struct{} }

func (p wslExitProbe) wait(ctx context.Context) error {
	close(p.started)
	<-ctx.Done()
	return ctx.Err()
}

type codexWSLExit struct{ wslExitProbe }
type splitWSLExit struct{ wslExitProbe }
type claudeWSLExit struct{ wslExitProbe }

func (p codexWSLExit) Exec(ctx context.Context, _, _ []string, _ string) (string, int, error) {
	return "", -1, p.wait(ctx)
}
func (p splitWSLExit) Exec(ctx context.Context, _, _ []string, _ string) (string, string, int, error) {
	return "", "", -1, p.wait(ctx)
}
func (p claudeWSLExit) Exec(ctx context.Context, _, _ []string, _, _ string) (string, string, int, error) {
	return "", "", -1, p.wait(ctx)
}

func TestWSLLauncherExitNeedsGuestStopConfirmation(t *testing.T) {
	for _, makeAdapter := range []func(wslExitProbe) agent.Adapter{
		func(p wslExitProbe) agent.Adapter {
			return codex.New(codex.Config{CodexPath: "/bin/codex", WSLDistro: "qa", Execer: codexWSLExit{p}})
		},
		func(p wslExitProbe) agent.Adapter {
			return minimax.New(minimax.Config{McodePath: "/bin/mcode", WSLDistro: "qa", Execer: splitWSLExit{p}})
		},
		func(p wslExitProbe) agent.Adapter {
			return zcode.New(zcode.Config{ZcodePath: "/bin/zcode", WSLDistro: "qa", Execer: splitWSLExit{p}})
		},
		func(p wslExitProbe) agent.Adapter {
			return claude.New(claude.Config{ClaudePath: "/bin/claude", WSLDistro: "qa", Execer: claudeWSLExit{p}})
		},
	} {
		p := wslExitProbe{started: make(chan struct{})}
		a := makeAdapter(p)
		t.Run(a.Name(), func(t *testing.T) {
			policy := agent.DefaultWatchdogPolicy()
			policy.StopConfirm = 20 * time.Millisecond
			sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
			t.Cleanup(sup.Shutdown)
			if err := sup.Register(a); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			h, err := sup.Submit(ctx, agent.Profile{Adapter: a.Name()}, agent.Task{TaskID: "stop", Kind: agent.KindGenerate})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.started:
			case <-ctx.Done():
				t.Fatal("launcher did not start")
			}
			h.Cancel()
			_, err = h.Result()
			status := h.(agent.ExecutionStatusHandle).ExecutionStatus()
			if !errors.Is(err, agent.ErrCancelUnconfirmed) && status.State != agent.ExecutionCancelUnconfirmed {
				t.Fatalf("launcher exit had no guest receipt: state=%s error=%v", status.State, err)
			}
		})
	}
}
