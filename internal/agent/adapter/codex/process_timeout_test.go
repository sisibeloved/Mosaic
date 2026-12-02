//go:build !windows

package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

func TestRealProcessDeadlineReportsTimeout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "codex-stub")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thr_timeout\"}'\n" +
		"sleep 5\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	adapter := New(Config{CodexPath: path, Timeout: 30 * time.Millisecond})
	session, err := adapter.Boot(context.Background(), agent.Profile{ProfileID: "p", Adapter: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	h, err := session.Run(context.Background(), agent.Task{TaskID: "t", Kind: agent.KindEvaluateIntent})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.Result()
	if err == nil || !strings.Contains(err.Error(), "任务超时") || strings.Contains(err.Error(), "无 agent_message") {
		t.Fatalf("真实进程沉默到期应明确报超时：%v", err)
	}
}
