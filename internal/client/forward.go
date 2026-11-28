package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"remoterun/internal/wire"
)

// Forward listens on listen and tunnels every accepted connection to
// host:port as seen from the server. ready is called with the bound address.
func (c *Client) Forward(ctx context.Context, listen, host string, port int, ready func(net.Addr)) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	defer ln.Close()
	if ready != nil {
		ready(ln.Addr())
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.forwardConn(ctx, nc, host, port)
		}()
	}
}

func (c *Client) forwardConn(ctx context.Context, local net.Conn, host string, port int) {
	fail := func(format string, args ...any) {
		c.log.Debug("forward connection failed", "err", fmt.Sprintf(format, args...))
		_ = local.Close()
	}

	conn, _, err := c.Dial(ctx)
	if err != nil {
		fail("%v", err)
		return
	}
	defer conn.Close()

	id := conn.NewStreamID()
	sink := &fwdSink{local: local, remoteEOF: make(chan struct{})}
	if err := conn.RegisterStream(id, sink); err != nil {
		fail("%v", err)
		return
	}
	defer conn.UnregisterStream(id)

	callCtx, cancel := context.WithTimeout(ctx, c.Timeout())
	err = conn.Call(callCtx, wire.MethodFwdConnect, wire.FwdConnectParams{ID: id, Host: host, Port: port}, nil)
	cancel()
	if err != nil {
		fail("%v", err)
		return
	}

	upDone := make(chan struct{})
	go func() {
		defer close(upDone)
		buf := make([]byte, c.ChunkSize())
		for {
			n, rerr := local.Read(buf)
			if n > 0 {
				if werr := conn.SendData(id, buf[:n]); werr != nil {
					_ = conn.Close()
					return
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					_ = conn.SendEOF(id)
				} else {
					_ = conn.Close()
				}
				return
			}
		}
	}()

	select {
	case <-upDone:
	case <-conn.Done():
	case <-ctx.Done():
	}
	select {
	case <-sink.remoteEOF:
	case <-conn.Done():
	case <-ctx.Done():
	}
	_ = local.Close()
}

type fwdSink struct {
	local     net.Conn
	remoteEOF chan struct{}
	once      sync.Once
}

func (s *fwdSink) Data(p []byte) error {
	_, err := s.local.Write(p)
	return err
}

func (s *fwdSink) CloseWrite() error {
	s.once.Do(func() { close(s.remoteEOF) })
	if cw, ok := s.local.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (s *fwdSink) Close() error {
	s.once.Do(func() { close(s.remoteEOF) })
	return nil
}
