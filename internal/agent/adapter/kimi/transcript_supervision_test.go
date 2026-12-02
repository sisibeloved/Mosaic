package kimi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sisibeloved/Mosaic/internal/agent"
)

func TestKimiTranscriptSilenceDoesNotTriggerPhaseCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native transcript helper uses POSIX sh; WSL is covered by the shared streaming tests")
	}
	for _, mode := range []string{"after_tool", "after_assistant"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "kimi")
			script := `#!/bin/sh
printf '%s\n' '{"role":"meta","type":"system.version","version":"2.7.2"}'
`
			if mode == "after_tool" {
				script += `printf '%s\n' '{"role":"assistant","tool_calls":[{"type":"function","id":"qac","function":{"name":"Bash","arguments":"{}"}}]}'
printf '%s\n' '{"role":"tool","tool_call_id":"qac","content":"ok"}'
`
			}
			script += `sleep .25
printf '%s\n' '{"role":"assistant","content":"{\"body\":\"OK\",\"declared_relations\":[]}"}'
`
			if mode == "after_assistant" {
				script += "sleep .25\n"
			}
			if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			policy := agent.DefaultWatchdogPolicy()
			policy.FirstResponse = 40 * time.Millisecond
			policy.StreamSilence = 40 * time.Millisecond
			policy.Tool = 40 * time.Millisecond
			policy.Grace = 30 * time.Millisecond
			sup := agent.NewSupervisor(agent.WithWatchdogPolicy(policy))
			t.Cleanup(sup.Shutdown)
			adapter := New(Config{KimiPath: path, WorkDir: dir})
			if err := sup.Register(adapter); err != nil {
				t.Fatal(err)
			}
			h, err := sup.Submit(context.Background(), agent.Profile{Adapter: adapter.Name()}, agent.Task{
				TaskID: "transcript-" + mode, Kind: agent.KindGenerate, Deadline: time.Now().Add(4 * time.Second),
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := h.Result()
			if err != nil || res.Data["body"] != "OK" {
				t.Fatalf("完整转录之间的不可观测静默不得触发阶段取消: err=%v result=%+v", err, res)
			}
		})
	}
}
