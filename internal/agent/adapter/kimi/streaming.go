package kimi

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sisibeloved/Mosaic/internal/wslenv"
)

type StreamOutput struct {
	Stream string
	Line   string
	EOF    bool
	Err    error
}

type ProcessResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type StreamingExecer interface {
	ExecStreaming(ctx context.Context, argv []string, env []string, dir string, stdin string, emit func(StreamOutput)) (ProcessResult, error)
}

func readProcessStream(r *os.File, stream string, raw *bytes.Buffer, emit func(StreamOutput), wg *sync.WaitGroup) {
	defer wg.Done()
	defer r.Close()
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			raw.WriteString(line)
			if emit != nil {
				emit(StreamOutput{Stream: stream, Line: strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")})
			}
		}
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			if emit != nil {
				emit(StreamOutput{Stream: stream, EOF: true, Err: err})
			}
			return
		}
	}
}

func runStreamingCommand(_ context.Context, cmd *exec.Cmd, env []string, dir, stdin string, emit func(StreamOutput)) (ProcessResult, error) {
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return ProcessResult{ExitCode: -1}, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		stdoutR.Close()
		stdoutW.Close()
		return ProcessResult{ExitCode: -1}, err
	}
	cmd.Env = env
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = bytes.NewReader([]byte(stdin))
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	cmd.WaitDelay = 10 * time.Second
	applySysProc(cmd)
	if err := cmd.Start(); err != nil {
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return ProcessResult{ExitCode: -1}, err
	}
	_ = stdoutW.Close()
	_ = stderrW.Close()
	var stdout, stderr bytes.Buffer
	var readers sync.WaitGroup
	readers.Add(2)
	go readProcessStream(stdoutR, "stdout", &stdout, emit, &readers)
	go readProcessStream(stderrR, "stderr", &stderr, emit, &readers)
	readersDone := make(chan struct{})
	go func() {
		readers.Wait()
		close(readersDone)
	}()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	waitErr := <-waitCh
	readerTimeout := false
	timer := time.NewTimer(cmd.WaitDelay)
	select {
	case <-readersDone:
	case <-timer.C:
		readerTimeout = true
		_ = stdoutR.Close()
		_ = stderrR.Close()
		<-readersDone
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	result := ProcessResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if waitErr != nil {
		if exit, ok := waitErr.(*exec.ExitError); ok {
			result.ExitCode = exit.ExitCode()
			return result, nil
		}
		result.ExitCode = -1
		return result, waitErr
	}
	if readerTimeout {
		result.ExitCode = -1
		return result, exec.ErrWaitDelay
	}
	return result, nil
}

func (p *processExecer) ExecStreaming(ctx context.Context, argv []string, env []string, dir string, stdin string, emit func(StreamOutput)) (ProcessResult, error) {
	return runStreamingCommand(ctx, exec.CommandContext(ctx, argv[0], argv[1:]...), env, dir, stdin, emit)
}

func (w *wslExecer) ExecStreaming(ctx context.Context, argv []string, env []string, dir string, stdin string, emit func(StreamOutput)) (ProcessResult, error) {
	env = wslenv.MergeForWSL(env, wslenv.NetEnv(w.distro))
	factory := w.commandContext
	if factory == nil {
		factory = exec.CommandContext
	}
	cmd := factory(ctx, "wsl.exe", wslArgs(w.distro, env, dir, argv)...)
	return runStreamingCommand(ctx, cmd, env, "", stdin, emit)
}
