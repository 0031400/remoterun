// Package client implements the CLI side: it dials a server and performs
// one operation per connection.
package client

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"time"

	"remoterun/internal/config"
	"remoterun/internal/secure"
	"remoterun/internal/wire"
)

// Version is reported to the server during hello.
const Version = "0.1.0"

// Client is bound to one server entry from the client config.
type Client struct {
	cfg   *config.Client
	entry config.ServerEntry
	key   []byte
	log   *slog.Logger
}

// New builds a client for one tag.
func New(cfg *config.Client, entry config.ServerEntry, log *slog.Logger) *Client {
	if log == nil {
		log = slog.Default()
	}
	return &Client{cfg: cfg, entry: entry, key: secure.DeriveKey(entry.PSK), log: log}
}

// Timeout is the per-call timeout from the config.
func (c *Client) Timeout() time.Duration {
	return time.Duration(c.cfg.Settings.TimeoutSeconds) * time.Second
}

// ChunkSize is the transfer chunk size from the config.
func (c *Client) ChunkSize() int { return c.cfg.Settings.ChunkSize.Int() }

// Dial connects, performs hello, and starts the read loop.
func (c *Client) Dial(ctx context.Context) (*wire.Conn, wire.HelloResult, error) {
	var hello wire.HelloResult
	dialer := net.Dialer{Timeout: c.Timeout(), KeepAlive: 30 * time.Second}
	nc, err := dialer.DialContext(ctx, "tcp", c.entry.Endpoint())
	if err != nil {
		return nil, hello, fmt.Errorf("connect %s: %w", c.entry.Endpoint(), err)
	}
	conn := wire.NewConn(nc, wire.Options{Key: c.key, Log: c.log})
	go func() {
		if err := conn.Serve(); err != nil {
			c.log.Debug("connection ended", "err", err)
		}
	}()

	callCtx, cancel := context.WithTimeout(ctx, c.Timeout())
	defer cancel()
	if err := conn.Call(callCtx, wire.MethodHello, wire.HelloParams{
		Proto:  wire.ProtoVersion,
		Client: fmt.Sprintf("remoterun/%s %s/%s", Version, runtime.GOOS, runtime.GOARCH),
	}, &hello); err != nil {
		_ = conn.Close()
		return nil, hello, fmt.Errorf("handshake with %s: %w", c.entry.Tag, err)
	}
	if hello.Proto != wire.ProtoVersion {
		_ = conn.Close()
		return nil, hello, fmt.Errorf("server %s speaks protocol %d, this CLI speaks %d", c.entry.Tag, hello.Proto, wire.ProtoVersion)
	}
	return conn, hello, nil
}

// Info fetches host information.
func Info(ctx context.Context, conn *wire.Conn) (wire.HostInfoResult, error) {
	var out wire.HostInfoResult
	err := conn.Call(ctx, wire.MethodHost, struct{}{}, &out)
	return out, err
}

// Run executes one command synchronously.
func Run(ctx context.Context, conn *wire.Conn, p wire.ExecParams) (wire.ExecResult, error) {
	var out wire.ExecResult
	err := conn.Call(ctx, wire.MethodExec, p, &out)
	return out, err
}
