package server

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"remoterun/internal/wire"
)

const (
	forwardDialTimeout = 5 * time.Second
	forwardBufSize     = 32 * 1024
)

type forwardSession struct {
	cc     *connState
	id     uint32
	target net.Conn
	mu     sync.Mutex
	closed bool
}

func (f *forwardSession) Data(p []byte) error {
	_, err := f.target.Write(p)
	return err
}

func (f *forwardSession) CloseWrite() error {
	if cw, ok := f.target.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (f *forwardSession) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	f.mu.Unlock()
	return f.target.Close()
}

func (cc *connState) forwardConnect(raw json.RawMessage) (any, *wire.Error) {
	var p wire.FwdConnectParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	if p.ID == 0 {
		return nil, wire.NewError(wire.CodeBadRequest, "id is required")
	}
	if strings.TrimSpace(p.Host) == "" || p.Port < 1 || p.Port > 65535 {
		return nil, wire.NewError(wire.CodeBadRequest, "host and a port in 1..65535 are required")
	}
	if !forwardAllowed(cc.srv.cfg.Settings.ForwardAllow, p.Host, p.Port) {
		return nil, wire.NewError(wire.CodeForwardDenied, "%s:%d is not in forward_allow", p.Host, p.Port)
	}
	addr := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	target, err := net.DialTimeout("tcp", addr, forwardDialTimeout)
	if err != nil {
		return nil, wire.NewError(wire.CodeForwardFailed, "dial %s: %v", addr, err)
	}
	sess := &forwardSession{cc: cc, id: p.ID, target: target}

	cc.mu.Lock()
	if _, busy := cc.forwards[p.ID]; busy {
		cc.mu.Unlock()
		_ = target.Close()
		return nil, wire.NewError(wire.CodeBusy, "stream %d is already open", p.ID)
	}
	cc.forwards[p.ID] = sess
	cc.mu.Unlock()

	if err := cc.conn.RegisterStream(p.ID, sess); err != nil {
		cc.forgetForward(p.ID)
		_ = target.Close()
		return nil, wire.NewError(wire.CodeInternal, "%v", err)
	}
	go sess.pump()
	return wire.FwdConnectResult{ID: p.ID}, nil
}

func (cc *connState) forwardClose(raw json.RawMessage) (any, *wire.Error) {
	var p wire.StreamIDParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	if sess := cc.forgetForward(p.ID); sess != nil {
		_ = sess.Close()
	}
	return struct{}{}, nil
}

func (cc *connState) forgetForward(id uint32) *forwardSession {
	cc.mu.Lock()
	sess := cc.forwards[id]
	delete(cc.forwards, id)
	cc.mu.Unlock()
	return sess
}

// pump copies the target's bytes to the client until the target EOFs.
func (f *forwardSession) pump() {
	buf := make([]byte, forwardBufSize)
	for {
		n, err := f.target.Read(buf)
		if n > 0 {
			if werr := f.cc.conn.SendData(f.id, buf[:n]); werr != nil {
				_ = f.Close()
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				f.cc.srv.log.Debug("forward read failed", "err", err)
			}
			_ = f.cc.conn.SendEOF(f.id)
			return
		}
	}
}

// forwardAllowed matches rules such as "10.0.0.5:80", "*:443" or "db:*".
// An empty rule list allows every target.
func forwardAllowed(rules []string, host string, port int) bool {
	if len(rules) == 0 {
		return true
	}
	host = strings.ToLower(host)
	wantPort := strconv.Itoa(port)
	for _, rule := range rules {
		rule = strings.ToLower(strings.TrimSpace(rule))
		if rule == "" {
			continue
		}
		rh, rp, err := net.SplitHostPort(rule)
		if err != nil {
			continue
		}
		if (rh == "*" || rh == host) && (rp == "*" || rp == wantPort) {
			return true
		}
	}
	return false
}
