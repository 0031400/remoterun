package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remoterun/internal/config"
	"remoterun/internal/server"
)

func startTestServer(t *testing.T, root string) int {
	t.Helper()
	cfg := &config.Server{
		Listen: "tcp://127.0.0.1:0",
		PSK:    "app-test-psk",
		Host:   "127.0.0.1",
		Settings: config.ServerSettings{
			DefaultTimeout:   10,
			MaxTimeout:       30,
			MaxOutputBytes:   1 << 20,
			MaxTransferBytes: 1 << 26,
			MaxConnections:   4,
			Root:             root,
			Shell:            "auto",
		},
	}
	srv := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
	})
	return srv.Addr().(*net.TCPAddr).Port
}

func writeClientConfig(t *testing.T, port int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "client.json")
	body := fmt.Sprintf(`{
		"servers":[{"tag":"local","address":"tcp://127.0.0.1:%d","psk":"app-test-psk"}],
		"settings":{"timeout_seconds":15,"chunk_size":32768,"output":"text"}
	}`, port)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestUsage(t *testing.T) {
	if code, _, _ := runCLI(t); code != ExitUsage {
		t.Fatalf("no args: exit = %d, want %d", code, ExitUsage)
	}
	if code, _, _ := runCLI(t, "bogus"); code != ExitUsage {
		t.Fatalf("unknown command: exit = %d", code)
	}
	code, out, _ := runCLI(t, "version")
	if code != ExitOK || !strings.Contains(out, Version) {
		t.Fatalf("version: exit=%d out=%q", code, out)
	}
	if code, out, _ := runCLI(t, "help"); code != ExitOK || !strings.Contains(out, "Usage:") {
		t.Fatalf("help: exit=%d", code)
	}
}

func TestClientInfoAndExec(t *testing.T) {
	root := t.TempDir()
	port := startTestServer(t, root)
	cfg := writeClientConfig(t, port)

	code, out, errOut := runCLI(t, "client", "-c", cfg, "-t", "local", "info")
	if code != ExitOK {
		t.Fatalf("info: exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "os:") || !strings.Contains(out, "hostname:") {
		t.Fatalf("info output = %q", out)
	}
	if strings.Contains(out, "tag:") || strings.Contains(out, "address:") {
		t.Fatalf("info should not show tag/address: %q", out)
	}

	code, _, errOut = runCLI(t, "client", "-c", cfg, "-t", "local", "exec", "--", "exit 4")
	if code != 4 {
		t.Fatalf("exec exit = %d, want 4 (stderr=%s)", code, errOut)
	}

	code, out, errOut = runCLI(t, "client", "-c", cfg, "-t", "local", "exec", "--json", "--", "echo cli-json")
	if code != ExitOK {
		t.Fatalf("exec --json: exit=%d stderr=%s", code, errOut)
	}
	var res struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("exec --json output is not JSON: %v (%q)", err, out)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "cli-json") {
		t.Fatalf("exec --json = %+v", res)
	}

	if code, _, _ := runCLI(t, "client", "-c", cfg, "-t", "nope", "info"); code != ExitUsage {
		t.Fatalf("unknown tag: exit = %d, want %d", code, ExitUsage)
	}
}

func TestClientTransfer(t *testing.T) {
	root := t.TempDir()
	port := startTestServer(t, root)
	cfg := writeClientConfig(t, port)

	local := filepath.Join(t.TempDir(), "cli-payload.bin")
	payload := bytes.Repeat([]byte("remoterun-cli-"), 8192)
	if err := os.WriteFile(local, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "sub", "cli-payload.bin")

	if code, _, errOut := runCLI(t, "client", "-c", cfg, "-t", "local", "put", local, remote); code != ExitOK {
		t.Fatalf("put: exit=%d stderr=%s", code, errOut)
	}

	back := filepath.Join(t.TempDir(), "cli-back.bin")
	if code, _, errOut := runCLI(t, "client", "-c", cfg, "-t", "local", "get", remote, back); code != ExitOK {
		t.Fatalf("get: exit=%d stderr=%s", code, errOut)
	}
	got, err := os.ReadFile(back)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("round-trip bytes differ")
	}

	if code, _, _ := runCLI(t, "client", "-c", cfg, "-t", "local", "ls", root); code != ExitUsage {
		t.Fatalf("ls should no longer be an action: exit=%d", code)
	}
}
