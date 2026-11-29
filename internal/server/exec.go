package server

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	execpkg "remoterun/internal/exec"
	"remoterun/internal/wire"
)

func (cc *connState) exec(ctx context.Context, raw json.RawMessage) (any, *wire.Error) {
	var p wire.ExecParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	if strings.TrimSpace(p.Command) == "" {
		return nil, wire.NewError(wire.CodeBadRequest, "command is required")
	}
	set := cc.srv.cfg.Settings
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = set.DefaultTimeout
	}
	if timeout > set.MaxTimeout {
		timeout = set.MaxTimeout
	}

	res, err := execpkg.Run(ctx, execpkg.Options{
		Command:      p.Command,
		Shell:        p.Shell,
		DefaultShell: set.Shell,
		Cwd:          p.Cwd,
		Env:          p.Env,
		Stdin:        p.Stdin,
		Timeout:      time.Duration(timeout) * time.Second,
		MaxOutput:    set.MaxOutputBytes.Int(),
	})
	if err != nil {
		return nil, wire.NewError(wire.CodeExecFailed, "%v", err)
	}
	return wire.ExecResult{
		ExitCode:   res.ExitCode,
		Stdout:     res.Stdout,
		Stderr:     res.Stderr,
		DurationMS: res.Duration.Milliseconds(),
		Truncated:  res.Truncated,
		TimedOut:   res.TimedOut,
	}, nil
}
