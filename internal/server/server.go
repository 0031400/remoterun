// Package server implements the listener side: it runs on the controlled
// host, accepts encrypted TCP connections and executes requests.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/user"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"remoterun/internal/config"
	execpkg "remoterun/internal/exec"
	"remoterun/internal/secure"
	"remoterun/internal/wire"
)

// Version is reported to clients during hello.
const Version = "0.1.0"

// Server accepts encrypted connections and serves requests.
type Server struct {
	cfg   *config.Server
	key   []byte
	log   *slog.Logger
	start time.Time

	mu     sync.Mutex
	ln     net.Listener
	closed bool
	conns  map[*wire.Conn]struct{}
	wg     sync.WaitGroup
}

// New builds a server from a validated configuration.
func New(cfg *config.Server, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg:   cfg,
		key:   secure.DeriveKey(cfg.PSK),
		log:   log,
		start: time.Now(),
		conns: make(map[*wire.Conn]struct{}),
	}
}

// Listen binds the configured address (port 0 picks an ephemeral port).
func (s *Server) Listen() (net.Addr, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.ln.Addr(), nil
	}
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	s.ln = ln
	s.log.Info("listening", "addr", ln.Addr().String())
	return ln.Addr(), nil
}

// Addr returns the bound address, or nil before Listen.
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// Serve accepts connections until ctx is cancelled or the listener fails.
func (s *Server) Serve(ctx context.Context) error {
	if _, err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-stop:
		}
	}()

	sem := make(chan struct{}, s.cfg.Settings.MaxConnections)
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		select {
		case sem <- struct{}{}:
		default:
			s.log.Warn("connection limit reached, rejecting", "peer", nc.RemoteAddr().String())
			_ = nc.Close()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-sem }()
			s.handleConn(nc)
		}()
	}
}

// Close stops the listener and every active connection.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.ln
	conns := make([]*wire.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	s.wg.Wait()
	return nil
}

func (s *Server) handleConn(nc net.Conn) {
	peer := nc.RemoteAddr().String()
	s.log.Debug("client connected", "peer", peer)
	cc := &connState{
		srv:       s,
		uploads:   make(map[uint32]*uploadSession),
		downloads: make(map[uint32]*downloadSession),
		forwards:  make(map[uint32]*forwardSession),
	}
	conn := wire.NewConn(nc, wire.Options{
		Key:     s.key,
		Log:     s.log,
		Server:  true,
		Handler: cc.dispatch,
		OnClose: cc.cleanup,
	})
	cc.conn = conn

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.conns[conn] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
	}()

	if err := conn.Serve(); err != nil {
		s.log.Debug("client disconnected", "peer", peer, "err", err)
	} else {
		s.log.Debug("client disconnected", "peer", peer)
	}
}

// connState is the per-connection state shared by all handlers.
type connState struct {
	srv   *Server
	conn  *wire.Conn
	ready atomic.Bool

	mu        sync.Mutex
	uploads   map[uint32]*uploadSession
	downloads map[uint32]*downloadSession
	forwards  map[uint32]*forwardSession
}

// cleanup releases every session owned by a closed connection.
func (cc *connState) cleanup() {
	cc.mu.Lock()
	ups := cc.uploads
	dls := cc.downloads
	fws := cc.forwards
	cc.uploads = make(map[uint32]*uploadSession)
	cc.downloads = make(map[uint32]*downloadSession)
	cc.forwards = make(map[uint32]*forwardSession)
	cc.mu.Unlock()

	for _, u := range ups {
		u.abort()
	}
	for _, d := range dls {
		d.close()
	}
	for _, f := range fws {
		_ = f.Close()
	}
}

func (cc *connState) dispatch(ctx context.Context, method string, raw json.RawMessage) (any, *wire.Error) {
	switch method {
	case wire.MethodHello:
		return cc.hello(raw)
	case wire.MethodPing:
		return cc.ping(raw)
	}
	if !cc.ready.Load() {
		return nil, wire.NewError(wire.CodeNotReady, "hello is required before %q", method)
	}
	switch method {
	case wire.MethodHost:
		return cc.srv.hostInfo(), nil
	case wire.MethodExec:
		return cc.exec(ctx, raw)
	case wire.MethodUploadBegin:
		return cc.uploadBegin(raw)
	case wire.MethodUploadFinish:
		return cc.uploadFinish(raw)
	case wire.MethodUploadAbort:
		return cc.uploadAbort(raw)
	case wire.MethodDownloadBegin:
		return cc.downloadBegin(raw)
	case wire.MethodDownloadStart:
		return cc.downloadStart(raw)
	case wire.MethodDownloadFinish:
		return cc.downloadFinish(raw, false)
	case wire.MethodDownloadAbort:
		return cc.downloadFinish(raw, true)
	case wire.MethodFwdConnect:
		return cc.forwardConnect(raw)
	case wire.MethodFwdClose:
		return cc.forwardClose(raw)
	default:
		return nil, wire.NewError(wire.CodeUnknownMethod, "unknown method %q", method)
	}
}

func (cc *connState) hello(raw json.RawMessage) (any, *wire.Error) {
	var p wire.HelloParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	if p.Proto != wire.ProtoVersion {
		cc.ready.Store(false)
		return nil, wire.NewError(wire.CodeProtoMismatch, "protocol %d is not supported (server speaks %d)", p.Proto, wire.ProtoVersion)
	}
	cc.ready.Store(true)
	cc.srv.log.Debug("handshake", "client", p.Client)
	return wire.HelloResult{
		Proto:    wire.ProtoVersion,
		Version:  Version,
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Hostname: hostname(),
		User:     username(),
		Cwd:      cwd(),
		Shells:   execpkg.AvailableShells(),
	}, nil
}

func (cc *connState) ping(raw json.RawMessage) (any, *wire.Error) {
	var p wire.PingParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	return wire.PingResult{T: p.T}, nil
}

func (s *Server) hostInfo() wire.HostInfoResult {
	home := ""
	if u, err := user.Current(); err == nil {
		home = u.HomeDir
	}
	return wire.HostInfoResult{
		OS:            runtime.GOOS,
		OSVersion:     osVersion(),
		Arch:          runtime.GOARCH,
		Hostname:      hostname(),
		User:          username(),
		Home:          home,
		Cwd:           cwd(),
		Shells:        execpkg.AvailableShells(),
		GoVersion:     runtime.Version(),
		NumCPU:        runtime.NumCPU(),
		UptimeSeconds: int64(time.Since(s.start).Seconds()),
	}
}

func decodeParams(raw json.RawMessage, dst any) *wire.Error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return wire.NewError(wire.CodeBadRequest, "invalid params: %v", err)
	}
	return nil
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

func username() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USERNAME")
}

func cwd() string {
	d, _ := os.Getwd()
	return d
}
