// Package exec runs one command synchronously on the controlled host.
package exec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Options describes one command to run.
type Options struct {
	Command      string
	Shell        string // auto | pwsh | powershell | cmd | bash | sh | absolute path
	DefaultShell string // server settings.shell
	Cwd          string
	Env          map[string]string
	Stdin        string
	Timeout      time.Duration
	MaxOutput    int
}

// Result is the captured outcome of one command.
type Result struct {
	ExitCode  int
	Stdout    string
	Stderr    string
	Duration  time.Duration
	Truncated bool
	TimedOut  bool
}

// Run executes opt.Command and waits for it to finish. It returns an error
// only for setup problems (no shell, bad cwd); a command that fails to start
// is reported through Result with exit code 127.
func Run(ctx context.Context, opt Options) (Result, error) {
	argv, err := shellCommand(opt)
	if err != nil {
		return Result{}, err
	}
	if opt.Cwd != "" {
		info, err := os.Stat(opt.Cwd)
		if err != nil {
			return Result{}, fmt.Errorf("cwd: %w", err)
		}
		if !info.IsDir() {
			return Result{}, fmt.Errorf("cwd: %s is not a directory", opt.Cwd)
		}
	}
	limit := opt.MaxOutput
	if limit <= 0 {
		limit = 2 << 20
	}

	start := time.Now()
	cmd := osexec.Command(argv[0], argv[1:]...)
	cmd.Dir = opt.Cwd
	cmd.Env = commandEnv(opt.Env)
	cmd.SysProcAttr = sysProcAttr()

	stdout := &limitWriter{limit: limit}
	stderr := &limitWriter{limit: limit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if opt.Stdin != "" {
		cmd.Stdin = strings.NewReader(opt.Stdin)
	}

	if err := cmd.Start(); err != nil {
		return Result{
			ExitCode: 127,
			Stderr:   err.Error(),
			Duration: time.Since(start),
		}, nil
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
	timedOut := false

	if opt.Timeout > 0 {
		timer := time.NewTimer(opt.Timeout)
		defer timer.Stop()
		select {
		case waitErr = <-done:
		case <-timer.C:
			timedOut = true
			killTree(cmd.Process)
			waitErr = <-done
		case <-ctx.Done():
			killTree(cmd.Process)
			waitErr = <-done
			return buildResult(start, stdout, stderr, waitErr, false), nil
		}
	} else {
		select {
		case waitErr = <-done:
		case <-ctx.Done():
			killTree(cmd.Process)
			waitErr = <-done
			return buildResult(start, stdout, stderr, waitErr, false), nil
		}
	}

	res := buildResult(start, stdout, stderr, waitErr, timedOut)
	return res, nil
}

func buildResult(start time.Time, stdout, stderr *limitWriter, waitErr error, timedOut bool) Result {
	res := Result{
		ExitCode:  exitCode(waitErr),
		Stdout:    decode(stdout.Bytes()),
		Stderr:    decode(stderr.Bytes()),
		Duration:  time.Since(start),
		Truncated: stdout.Truncated() || stderr.Truncated(),
		TimedOut:  timedOut,
	}
	if timedOut {
		res.ExitCode = 124
	}
	if stdout.Truncated() {
		res.Stdout += "\n... [truncated]"
	}
	if stderr.Truncated() {
		res.Stderr += "\n... [truncated]"
	}
	return res
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *osexec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code >= 0 {
			return code
		}
		return 1
	}
	if errors.Is(err, osexec.ErrNotFound) {
		return 127
	}
	return 1
}

func commandEnv(overrides map[string]string) []string {
	env := os.Environ()
	seen := make(map[string]bool, len(env))
	for i, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		seen[key] = true
		_ = i
	}
	if !seen["PYTHONIOENCODING"] {
		env = append(env, "PYTHONIOENCODING=utf-8")
	}
	if !seen["LC_ALL"] {
		env = append(env, "LC_ALL=C.UTF-8")
	}
	for k, v := range overrides {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			continue
		}
		// Later entries win in the child environment on all supported OSes.
		env = append(env, k+"="+v)
	}
	return env
}

// shellCommand resolves the shell and assembles argv.
func shellCommand(opt Options) ([]string, error) {
	shell := strings.TrimSpace(opt.Shell)
	if shell == "" || shell == "auto" {
		shell = strings.TrimSpace(opt.DefaultShell)
	}
	if shell == "" || shell == "auto" {
		shell = firstAvailable(autoShells())
		if shell == "" {
			return nil, errors.New("no usable shell found")
		}
	}
	return append([]string{shell}, shellArgs(filepath.Base(shell), opt.Command)...), nil
}

func firstAvailable(names []string) string {
	for _, name := range names {
		if p, err := osexec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// limitWriter keeps at most limit bytes but always drains its input so the
// child process never blocks on a full pipe.
type limitWriter struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
}

func (w *limitWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	room := w.limit - len(w.buf)
	if room <= 0 {
		w.truncated = true
		return len(p), nil
	}
	if len(p) > room {
		w.buf = append(w.buf, p[:room]...)
		w.truncated = true
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func (w *limitWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf
}

func (w *limitWriter) Truncated() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.truncated
}

// discard keeps io referenced for platform helpers.
var _ = io.Discard
