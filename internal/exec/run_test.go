package exec

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestEcho(t *testing.T) {
	res, err := Run(context.Background(), Options{
		Command:   "echo hello-rr",
		Timeout:   30 * time.Second,
		MaxOutput: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit = %d, stderr = %q", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "hello-rr") {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	if res.Duration <= 0 {
		t.Fatal("duration was not measured")
	}
}

func TestExitCode(t *testing.T) {
	res, err := Run(context.Background(), Options{
		Command:   "exit 3",
		Timeout:   30 * time.Second,
		MaxOutput: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("exit = %d, want 3 (stdout=%q stderr=%q)", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestStdin(t *testing.T) {
	cmd := "cat"
	shell := ""
	if runtime.GOOS == "windows" {
		// "more" is a PowerShell alias for Out-Host, so pin cmd.exe.
		cmd = "findstr /r ."
		shell = "cmd"
	}
	res, err := Run(context.Background(), Options{
		Command:   cmd,
		Shell:     shell,
		Stdin:     "piped-through-stdin\n",
		Timeout:   30 * time.Second,
		MaxOutput: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(res.Stdout), "piped-through-stdin") {
		t.Fatalf("stdout = %q, stderr = %q", res.Stdout, res.Stderr)
	}
}

func TestTimeoutKillsProcess(t *testing.T) {
	cmd := "sleep 10"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 10"
	}
	start := time.Now()
	res, err := Run(context.Background(), Options{
		Command:   cmd,
		Timeout:   400 * time.Millisecond,
		MaxOutput: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatalf("TimedOut = false (exit %d)", res.ExitCode)
	}
	if res.ExitCode != 124 {
		t.Fatalf("exit = %d, want 124", res.ExitCode)
	}
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("command was not killed in time: %v", elapsed)
	}
}

func TestTruncation(t *testing.T) {
	cmd := "seq 1 2000"
	if runtime.GOOS == "windows" {
		cmd = "1..2000 | ForEach-Object { \"line $_\" }"
	}
	res, err := Run(context.Background(), Options{
		Command:   cmd,
		Timeout:   30 * time.Second,
		MaxOutput: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated {
		t.Fatalf("Truncated = false (stdout %d bytes)", len(res.Stdout))
	}
	if !strings.HasSuffix(res.Stdout, "... [truncated]") {
		t.Fatalf("stdout = %q", res.Stdout)
	}
	if len(res.Stdout) > 200 {
		t.Fatalf("stdout grew past the limit: %d bytes", len(res.Stdout))
	}
}

func TestBadCwd(t *testing.T) {
	if _, err := Run(context.Background(), Options{
		Command: "echo x",
		Cwd:     "Z:\\definitely\\missing\\remoterun",
		Timeout: time.Second,
	}); err == nil {
		t.Fatal("expected an error for a missing cwd")
	}
}
