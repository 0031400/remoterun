package wire

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"remoterun/internal/secure"
)

func echoHandler(ctx context.Context, method string, params json.RawMessage) (any, *Error) {
	switch method {
	case MethodPing:
		var p PingParams
		_ = json.Unmarshal(params, &p)
		return PingResult{T: p.T}, nil
	case "echo":
		var v map[string]string
		_ = json.Unmarshal(params, &v)
		return v, nil
	case "fail":
		return nil, NewError(CodeNotFound, "nope")
	default:
		return nil, NewError(CodeUnknownMethod, "unknown %q", method)
	}
}

func newPipeConns(t *testing.T) (*Conn, *Conn) {
	t.Helper()
	a, b := net.Pipe()
	key := secure.DeriveKey("test")
	srv := NewConn(a, Options{Key: key, Server: true, Handler: echoHandler})
	cli := NewConn(b, Options{Key: key, Handler: echoHandler})
	go func() { _ = srv.Serve() }()
	go func() { _ = cli.Serve() }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = cli.Close()
	})
	return cli, srv
}

func TestCall(t *testing.T) {
	cli, srv := newPipeConns(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var ping PingResult
	if err := cli.Call(ctx, MethodPing, PingParams{T: 42}, &ping); err != nil {
		t.Fatalf("ping: %v (cli err=%v srv err=%v)", err, cli.Err(), srv.Err())
	}
	if ping.T != 42 {
		t.Fatalf("ping echo = %d", ping.T)
	}

	var echo map[string]string
	if err := cli.Call(ctx, "echo", map[string]string{"a": "b"}, &echo); err != nil {
		t.Fatalf("echo: %v", err)
	}
	if echo["a"] != "b" {
		t.Fatalf("echo = %v", echo)
	}

	err := cli.Call(ctx, "fail", nil, nil)
	var rerr *Error
	if !asError(err, &rerr) {
		t.Fatalf("fail: err = %v, want *Error", err)
	}
	if rerr.Code != CodeNotFound {
		t.Fatalf("error code = %q", rerr.Code)
	}
}

func TestDataStream(t *testing.T) {
	cli, srv := newPipeConns(t)
	sink := &collectSink{}
	id := srv.NewStreamID()
	if err := srv.RegisterStream(id, sink); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][]byte{[]byte("hello"), []byte("world")} {
		if err := cli.SendData(id, p); err != nil {
			t.Fatalf("send data: %v", err)
		}
	}
	if err := cli.SendEOF(id); err != nil {
		t.Fatalf("send eof: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sink.mu.Lock()
		closed := sink.closed
		sink.mu.Unlock()
		if closed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if string(sink.data) != "helloworld" {
		t.Fatalf("received %q", sink.data)
	}
	if !sink.closed {
		t.Fatal("EOF was not delivered")
	}
}

func TestUnregisteredStreamClosesConn(t *testing.T) {
	cli, srv := newPipeConns(t)
	if err := cli.SendData(777, []byte("x")); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case <-srv.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("server did not close on unregistered stream")
	}
	if srv.Err() == nil {
		t.Fatal("server closed without an error")
	}
}

func TestCallAfterClose(t *testing.T) {
	cli, _ := newPipeConns(t)
	_ = cli.Close()
	ctx := context.Background()
	if err := cli.Call(ctx, MethodPing, PingParams{T: 1}, nil); err == nil {
		t.Fatal("Call on a closed conn succeeded")
	}
}

func TestStreamIDParity(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	key := secure.DeriveKey("k")
	cli := NewConn(a, Options{Key: key})
	srv := NewConn(b, Options{Key: key, Server: true})
	if id := cli.NewStreamID(); id%2 != 1 {
		t.Fatalf("client id = %d, want odd", id)
	}
	if id := srv.NewStreamID(); id%2 != 0 {
		t.Fatalf("server id = %d, want even", id)
	}
}

type collectSink struct {
	mu     sync.Mutex
	data   []byte
	closed bool
}

func (s *collectSink) Data(p []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append(s.data, p...)
	return nil
}

func (s *collectSink) CloseWrite() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *collectSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func asError(err error, target **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*target = e
	}
	return ok
}
