package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"remoterun/internal/client"
	"remoterun/internal/config"
	"remoterun/internal/server"
	"remoterun/internal/wire"
)

type harness struct {
	dir     string
	srv     *server.Server
	cliCfg  *config.Client
	cl      *client.Client
	ctx     context.Context
	cleanup func()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	srvCfg := &config.Server{
		Listen: "tcp://127.0.0.1:0",
		PSK:    "e2e-test-psk",
		Host:   "127.0.0.1",
		Port:   0,
		Settings: config.ServerSettings{
			DefaultTimeout:   10,
			MaxTimeout:       30,
			MaxOutputBytes:   1 << 20,
			MaxTransferBytes: 1 << 28,
			MaxConnections:   8,
			Root:             dir,
			Shell:            "auto",
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(srvCfg, logger)

	ctx, cancel := context.WithCancel(context.Background())
	if _, err := srv.Listen(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ctx) }()
	addr := srv.Addr().(*net.TCPAddr)

	cliCfg := &config.Client{
		Servers: []config.ServerEntry{{
			Tag:     "e2e",
			Address: fmt.Sprintf("tcp://127.0.0.1:%d", addr.Port),
			PSK:     "e2e-test-psk",
			Host:    "127.0.0.1",
			Port:    addr.Port,
		}},
		Settings: config.ClientSettings{TimeoutSeconds: 15, ChunkSize: 32768, Output: "text"},
	}
	cl := client.New(cliCfg, cliCfg.Servers[0], logger)

	h := &harness{dir: dir, srv: srv, cliCfg: cliCfg, cl: cl, ctx: ctx}
	h.cleanup = func() {
		cancel()
		_ = srv.Close()
	}
	t.Cleanup(h.cleanup)
	return h
}

func (h *harness) dial(t *testing.T) (*wire.Conn, wire.HelloResult) {
	t.Helper()
	conn, hello, err := h.cl.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, hello
}

func TestHelloAndInfo(t *testing.T) {
	h := newHarness(t)
	conn, hello := h.dial(t)
	if hello.Proto != wire.ProtoVersion {
		t.Fatalf("hello proto = %d", hello.Proto)
	}
	if hello.OS != runtime.GOOS {
		t.Fatalf("hello os = %q", hello.OS)
	}
	info, err := client.Info(context.Background(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if info.Hostname == "" || info.OS != runtime.GOOS || info.NumCPU < 1 {
		t.Fatalf("unexpected info: %+v", info)
	}
	if len(info.Shells) == 0 {
		t.Fatal("server reported no shells")
	}
}

func TestExec(t *testing.T) {
	h := newHarness(t)
	conn, _ := h.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	res, err := client.Run(ctx, conn, wire.ExecParams{Command: "echo e2e-marker"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "e2e-marker") {
		t.Fatalf("exec = %+v", res)
	}

	res, err = client.Run(ctx, conn, wire.ExecParams{Command: "exit 7"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 7 {
		t.Fatalf("exit code = %d, want 7", res.ExitCode)
	}

	cwdCmd := "pwd"
	if runtime.GOOS == "windows" {
		cwdCmd = "(Get-Location).Path"
	}
	res, err = client.Run(ctx, conn, wire.ExecParams{Command: cwdCmd, Cwd: h.dir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(res.Stdout), strings.ToLower(h.dir)) {
		t.Fatalf("cwd output = %q, want %q", res.Stdout, h.dir)
	}
}

func TestTransfers(t *testing.T) {
	h := newHarness(t)
	conn, _ := h.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	remoteDir := filepath.Join(h.dir, "sub")
	local := filepath.Join(t.TempDir(), "payload.bin")
	payload := randomBytes(t, 3<<20)
	if err := os.WriteFile(local, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(remoteDir, "payload.bin")

	up, err := h.cl.Put(ctx, conn, local, remote, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if up.Size != int64(len(payload)) || up.SHA256 != shaHex(payload) {
		t.Fatalf("upload result = %+v", up)
	}

	got := filepath.Join(t.TempDir(), "roundtrip.bin")
	info, err := h.cl.Get(ctx, conn, remote, got, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.TotalSize != int64(len(payload)) {
		t.Fatalf("download info = %+v", info)
	}
	back, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, payload) {
		t.Fatal("downloaded bytes differ")
	}

	// Upload resume: a matching .part file must be continued, not restarted.
	resumeRemote := filepath.Join(remoteDir, "resume.bin")
	part := filepath.Join(remoteDir, ".resume.bin.part")
	if err := os.WriteFile(part, payload[:70000], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cl.Put(ctx, conn, local, resumeRemote, true, nil); err != nil {
		t.Fatalf("resume upload: %v", err)
	}
	if got, err := os.ReadFile(resumeRemote); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("resumed upload differs: err=%v", err)
	}

	// Download resume: a local .part prefix must be reused.
	dl := filepath.Join(t.TempDir(), "resume-download.bin")
	if err := os.WriteFile(dl+client.PartSuffix, payload[:50000], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cl.Get(ctx, conn, remote, dl, true, nil); err != nil {
		t.Fatalf("resume download: %v", err)
	}
	if got, err := os.ReadFile(dl); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("resumed download differs: err=%v", err)
	}
}

func TestWrongPSK(t *testing.T) {
	h := newHarness(t)
	bad := *h.cliCfg
	bad.Servers = append([]config.ServerEntry(nil), h.cliCfg.Servers...)
	bad.Servers[0].PSK = "definitely-the-wrong-secret"
	cl := client.New(&bad, bad.Servers[0], slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, _, err := cl.Dial(context.Background()); err == nil {
		t.Fatal("handshake with a wrong PSK succeeded")
	}
}

func TestPathJail(t *testing.T) {
	h := newHarness(t)
	conn, _ := h.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	local := filepath.Join(t.TempDir(), "jail.bin")
	if err := os.WriteFile(local, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(h.dir), "remoterun-outside.bin")

	var rerr *wire.Error
	_, err := h.cl.Put(ctx, conn, local, outside, false, nil)
	if err == nil || !asWireError(err, &rerr) || rerr.Code != wire.CodePermissionDenied {
		t.Fatalf("put outside root: %v, want permission_denied", err)
	}
	_, err = h.cl.Get(ctx, conn, outside, filepath.Join(t.TempDir(), "jail-back.bin"), false, nil)
	if err == nil || !asWireError(err, &rerr) || rerr.Code != wire.CodePermissionDenied {
		t.Fatalf("get outside root: %v, want permission_denied", err)
	}
}

func TestForwarding(t *testing.T) {
	h := newHarness(t)

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	echoAddr := echo.Addr().(*net.TCPAddr)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addrCh := make(chan net.Addr, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := h.cl.Forward(ctx, "127.0.0.1:0", "127.0.0.1", echoAddr.Port, func(a net.Addr) {
			addrCh <- a
		})
		if err != nil && ctx.Err() == nil {
			t.Errorf("forward: %v", err)
		}
	}()

	var local net.Addr
	select {
	case local = <-addrCh:
	case <-time.After(5 * time.Second):
		t.Fatal("forward listener did not start")
	}

	conn, err := net.Dial("tcp", local.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	msg := []byte("hello-through-the-tunnel")
	if _, err := conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if !bytes.Equal(buf, msg) {
		t.Fatalf("echo = %q", buf)
	}

	cancel()
	wg.Wait()
}

func TestForwardDenied(t *testing.T) {
	h := newHarness(t)
	conn, _ := h.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := conn.Call(ctx, wire.MethodFwdConnect, wire.FwdConnectParams{ID: conn.NewStreamID(), Host: "127.0.0.1", Port: 9}, nil)
	if err == nil {
		t.Fatal("forwarding to a closed port succeeded")
	}
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func asWireError(err error, target **wire.Error) bool {
	e, ok := err.(*wire.Error)
	if ok {
		*target = e
	}
	return ok
}
