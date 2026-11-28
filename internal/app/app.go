// Package app wires the CLI to the server and client implementations.
//
// The CLI is deliberately strict:
//
//	remoterun server -c <config file>
//	remoterun client -c <config file> -t <tag> <action> [action flags] [args]
//
// Connection settings never come from flags other than -c, and never from
// environment variables.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"remoterun/internal/client"
	"remoterun/internal/config"
	"remoterun/internal/server"
	"remoterun/internal/wire"
)

// Version is the CLI/server version.
const Version = "0.1.0"

// Exit codes.
const (
	ExitOK     = 0
	ExitError  = 1
	ExitUsage  = 2
	ExitSigInt = 130
)

const usageText = `remoterun - encrypted TCP remote control and file transfer

Usage:
  remoterun server -c <server config>
  remoterun client -c <client config> -t <tag> <action> [flags] [args]
  remoterun help
  remoterun version

Actions (client):
  info                              show remote host information
  exec [flags] -- <command>         run a command synchronously
      --shell auto|pwsh|powershell|cmd|bash|sh|/abs/path
      --cwd DIR   --timeout SECONDS   --stdin TEXT   --json
  put [--resume] LOCAL REMOTE       upload a file
  get [--resume] REMOTE LOCAL       download a file
  fwd [--listen 127.0.0.1:0] HOST:PORT
                                    forward a local port to the server's view

Configuration is read only from the JSON file passed with -c. No environment
variables are used.

server.json:
{
  "listen": "tcp://0.0.0.0:40000",
  "psk": "change-this-shared-secret",
  "debug": false,
  "settings": {
    "default_timeout": 60,
    "max_timeout": 3600,
    "max_output_bytes": 2097152,
    "max_transfer_bytes": 1073741824,
    "max_connections": 16,
    "root": "",
    "shell": "auto",
    "forward_allow": []
  }
}

client.json:
{
  "servers": [
    {"tag": "dev", "address": "tcp://1.2.3.4:40000", "psk": "change-this-shared-secret"}
  ],
  "debug": false,
  "settings": {"timeout_seconds": 120, "chunk_size": 61440, "output": "text"}
}
`

// Main runs the CLI and returns the process exit code.
func Main(args []string) int {
	return Run(context.Background(), args, os.Stdout, os.Stderr)
}

// Run executes one CLI invocation.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return ExitOK
	case "version", "--version", "-V":
		fmt.Fprintf(stdout, "remoterun %s\n", Version)
		return ExitOK
	case "server":
		return runServer(ctx, args[1:], stdout, stderr)
	case "client":
		return runClient(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "remoterun: unknown command %q\n\n", args[0])
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}
}

func runServer(ctx context.Context, args []string, _, stderr io.Writer) int {
	fs := newFlagSet("remoterun server", stderr)
	configPath := fs.String("c", "", "path to the server config file")
	switch code := parse(fs, args); code {
	case parseOK:
	case parseHelp:
		return ExitOK
	default:
		return ExitUsage
	}
	if *configPath == "" || fs.NArg() != 0 {
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}
	cfg, err := config.LoadServer(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "remoterun: %v\n", err)
		return ExitUsage
	}
	logger := newLogger(cfg.Debug, stderr)
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(cfg, logger)
	if err := srv.Serve(ctx); err != nil {
		fmt.Fprintf(stderr, "remoterun: %v\n", err)
		return ExitError
	}
	return ExitOK
}

func runClient(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("remoterun client", stderr)
	configPath := fs.String("c", "", "path to the client config file")
	tag := fs.String("t", "", "server tag from the config")
	switch code := parse(fs, args); code {
	case parseOK:
	case parseHelp:
		return ExitOK
	default:
		return ExitUsage
	}
	rest := fs.Args()
	if *configPath == "" || *tag == "" || len(rest) == 0 {
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}
	cfg, err := config.LoadClient(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "remoterun: %v\n", err)
		return ExitUsage
	}
	entry, err := cfg.Pick(*tag)
	if err != nil {
		fmt.Fprintf(stderr, "remoterun: %v\n", err)
		return ExitUsage
	}
	logger := newLogger(cfg.Debug, stderr)
	cl := client.New(cfg, entry, logger)

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runAction(ctx, cl, cfg, rest[0], rest[1:], stdout, stderr)
}

func runAction(ctx context.Context, cl *client.Client, cfg *config.Client, action string, args []string, stdout, stderr io.Writer) int {
	switch action {
	case "info":
		return actionInfo(ctx, cl, cfg, args, stdout, stderr)
	case "exec":
		return actionExec(ctx, cl, cfg, args, stdout, stderr)
	case "put":
		return actionPut(ctx, cl, cfg, args, stdout, stderr)
	case "get":
		return actionGet(ctx, cl, cfg, args, stdout, stderr)
	case "fwd":
		return actionFwd(ctx, cl, cfg, args, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "remoterun: unknown action %q\n\n", action)
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}
}

func actionInfo(ctx context.Context, cl *client.Client, cfg *config.Client, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("client info", stderr)
	jsonOut := fs.Bool("json", defaultJSON(cfg), "print JSON")
	if code := requireFlags(fs, args, 0, stderr); code != ExitOK {
		return code
	}
	conn, _, err := cl.Dial(ctx)
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	defer conn.Close()

	callCtx, cancel := context.WithTimeout(ctx, cl.Timeout())
	defer cancel()
	res, err := client.Info(callCtx, conn)
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	if *jsonOut {
		return printJSON(stdout, res, stderr)
	}
	fmt.Fprintf(stdout, "os:        %s %s\n", res.OS, res.OSVersion)
	fmt.Fprintf(stdout, "arch:      %s\n", res.Arch)
	fmt.Fprintf(stdout, "hostname:  %s\n", res.Hostname)
	return ExitOK
}

func actionExec(ctx context.Context, cl *client.Client, cfg *config.Client, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("client exec", stderr)
	shell := fs.String("shell", "", "auto, pwsh, powershell, cmd, bash, sh or an absolute path")
	cwd := fs.String("cwd", "", "working directory on the server")
	timeout := fs.Int("timeout", 0, "timeout in seconds (0 uses the server default)")
	stdin := fs.String("stdin", "", "text piped to the command's stdin")
	jsonOut := fs.Bool("json", defaultJSON(cfg), "print JSON")
	if code := parseAction(fs, args); code != ExitOK {
		return code
	}
	command := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(command) == "" {
		fmt.Fprint(stderr, "remoterun: exec needs a command, e.g. remoterun client ... exec -- \"uname -a\"\n")
		return ExitUsage
	}
	conn, _, err := cl.Dial(ctx)
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	defer conn.Close()

	callTimeout := cl.Timeout()
	if *timeout > 0 {
		callTimeout = time.Duration(*timeout)*time.Second + 30*time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	res, err := client.Run(callCtx, conn, wire.ExecParams{
		Command: command,
		Shell:   *shell,
		Cwd:     *cwd,
		Stdin:   *stdin,
		Timeout: *timeout,
	})
	if err != nil {
		remoteError(stderr, err)
		if errors.Is(ctx.Err(), context.Canceled) {
			return ExitSigInt
		}
		return ExitError
	}
	if *jsonOut {
		if code := printJSON(stdout, res, stderr); code != ExitOK {
			return code
		}
	} else {
		if res.Stdout != "" {
			fmt.Fprint(stdout, res.Stdout)
			if !strings.HasSuffix(res.Stdout, "\n") {
				fmt.Fprintln(stdout)
			}
		}
		if res.Stderr != "" {
			fmt.Fprint(stderr, res.Stderr)
			if !strings.HasSuffix(res.Stderr, "\n") {
				fmt.Fprintln(stderr)
			}
		}
		fmt.Fprintf(stderr, "exit=%d (%dms)", res.ExitCode, res.DurationMS)
		if res.TimedOut {
			fmt.Fprint(stderr, " timed out")
		}
		if res.Truncated {
			fmt.Fprint(stderr, " truncated")
		}
		fmt.Fprintln(stderr)
	}
	return res.ExitCode
}

func actionPut(ctx context.Context, cl *client.Client, cfg *config.Client, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("client put", stderr)
	resume := fs.Bool("resume", false, "continue a partial upload")
	jsonOut := fs.Bool("json", defaultJSON(cfg), "print JSON")
	if code := requireFlags(fs, args, 2, stderr); code != ExitOK {
		return code
	}
	pos := fs.Args()
	conn, _, err := cl.Dial(ctx)
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	defer conn.Close()

	progress := newProgress(stderr, *jsonOut)
	res, err := cl.Put(ctx, conn, pos[0], pos[1], *resume, progress.update)
	progress.done()
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	if *jsonOut {
		return printJSON(stdout, res, stderr)
	}
	fmt.Fprintf(stdout, "uploaded %s -> %s (%d bytes, sha256 %s)\n", pos[0], res.Path, res.Size, res.SHA256)
	return ExitOK
}

func actionGet(ctx context.Context, cl *client.Client, cfg *config.Client, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("client get", stderr)
	resume := fs.Bool("resume", false, "continue a partial download")
	jsonOut := fs.Bool("json", defaultJSON(cfg), "print JSON")
	if code := requireFlags(fs, args, 2, stderr); code != ExitOK {
		return code
	}
	pos := fs.Args()
	conn, _, err := cl.Dial(ctx)
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	defer conn.Close()

	progress := newProgress(stderr, *jsonOut)
	info, err := cl.Get(ctx, conn, pos[0], pos[1], *resume, progress.update)
	progress.done()
	if err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	if *jsonOut {
		return printJSON(stdout, info, stderr)
	}
	fmt.Fprintf(stdout, "downloaded %s -> %s (%d bytes, sha256 %s)\n", pos[0], pos[1], info.TotalSize, info.SHA256)
	return ExitOK
}

func actionFwd(ctx context.Context, cl *client.Client, cfg *config.Client, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("client fwd", stderr)
	listen := fs.String("listen", "127.0.0.1:0", "local address to listen on")
	if code := requireFlags(fs, args, 1, stderr); code != ExitOK {
		return code
	}
	host, portStr, err := net.SplitHostPort(fs.Arg(0))
	if err != nil || host == "" {
		fmt.Fprintf(stderr, "remoterun: %q must be HOST:PORT\n", fs.Arg(0))
		return ExitUsage
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		fmt.Fprintf(stderr, "remoterun: invalid port in %q\n", fs.Arg(0))
		return ExitUsage
	}

	ready := func(addr net.Addr) {
		fmt.Fprintf(stdout, "forwarding %s -> %s:%d\n", addr, host, port)
	}
	if err := cl.Forward(ctx, *listen, host, port, ready); err != nil {
		remoteError(stderr, err)
		return ExitError
	}
	if ctx.Err() != nil {
		return ExitOK
	}
	return ExitOK
}

// ---------------------------------------------------------------- helpers

type parseResult int

const (
	parseOK parseResult = iota
	parseHelp
	parseError
)

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: remoterun %s [flags] [args]\n", name)
		fs.PrintDefaults()
	}
	return fs
}

func parse(fs *flag.FlagSet, args []string) parseResult {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return parseHelp
		}
		return parseError
	}
	return parseOK
}

// parseAction parses action flags and maps the result to an exit code.
func parseAction(fs *flag.FlagSet, args []string) int {
	switch parse(fs, args) {
	case parseOK, parseHelp:
		return ExitOK
	default:
		return ExitUsage
	}
}

// requireFlags parses args and checks the number of positional arguments.
func requireFlags(fs *flag.FlagSet, args []string, n int, stderr io.Writer) int {
	if code := parseAction(fs, args); code != ExitOK {
		return code
	}
	if fs.NArg() != n {
		fmt.Fprintf(stderr, "%s: expected %d argument(s), got %d\n", fs.Name(), n, fs.NArg())
		fs.Usage()
		return ExitUsage
	}
	return ExitOK
}

func defaultJSON(cfg *config.Client) bool {
	return cfg.Settings.Output == "json"
}

func newLogger(debug bool, w io.Writer) *slog.Logger {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}

func remoteError(w io.Writer, err error) {
	var rerr *wire.Error
	if errors.As(err, &rerr) {
		fmt.Fprintf(w, "remoterun: %s: %s\n", rerr.Code, rerr.Message)
		return
	}
	fmt.Fprintf(w, "remoterun: %v\n", err)
}
