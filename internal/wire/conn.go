package wire

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"

	"remoterun/internal/secure"
)

// StreamSink consumes DATA frames for one stream.
//
// CloseWrite is called when the peer half-closes the stream (a zero-length
// DATA frame). Close is called when the connection is closed and the sink
// should release its resource.
type StreamSink interface {
	Data(p []byte) error
	CloseWrite() error
	Close() error
}

// Handler serves one inbound control request.
type Handler func(ctx context.Context, method string, params json.RawMessage) (any, *Error)

// Options configures a Conn.
type Options struct {
	// Key is the 16-byte AES key (see secure.DeriveKey).
	Key []byte
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Handler serves inbound requests. It may be nil on the CLI side.
	Handler Handler
	// Server selects even stream ids (the CLI uses odd ids).
	Server bool
	// OnClose runs after the connection closes, before sinks are released?
	// It runs after sinks are closed.
	OnClose func()
}

// Conn is one encrypted TCP connection.
type Conn struct {
	nc      net.Conn
	key     []byte
	log     *slog.Logger
	handler Handler
	onClose func()

	wmu  sync.Mutex
	werr error

	reqMu  sync.Mutex
	nextID uint32

	pmu     sync.Mutex
	pending map[uint32]chan *Response

	smu        sync.Mutex
	streams    map[uint32]StreamSink
	nextStream uint32

	ctx    context.Context
	cancel context.CancelFunc

	done      chan struct{}
	closeOnce sync.Once
	errMu     sync.Mutex
	err       error
}

// NewConn wraps an established TCP connection.
func NewConn(nc net.Conn, opt Options) *Conn {
	logger := opt.Log
	if logger == nil {
		logger = slog.Default()
	}
	first := uint32(1)
	if opt.Server {
		first = 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Conn{
		nc:         nc,
		key:        opt.Key,
		log:        logger,
		handler:    opt.Handler,
		onClose:    opt.OnClose,
		pending:    make(map[uint32]chan *Response),
		streams:    make(map[uint32]StreamSink),
		nextStream: first,
		ctx:        ctx,
		cancel:     cancel,
		done:       make(chan struct{}),
	}
}

// Serve reads frames until the connection fails or is closed.
func (c *Conn) Serve() error {
	defer c.Close()
	for {
		typ, payload, err := c.readFrame()
		if err != nil {
			c.fail(err)
			return err
		}
		switch typ {
		case TypeCtrl:
			if err := c.handleCtrl(payload); err != nil {
				c.fail(err)
				return err
			}
		case TypeData:
			if err := c.handleData(payload); err != nil {
				c.fail(err)
				return err
			}
		}
	}
}

// Call sends one request and waits for its response.
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	select {
	case <-c.done:
		return c.closedError()
	default:
	}
	c.reqMu.Lock()
	defer c.reqMu.Unlock()

	id := c.nextID
	c.nextID++

	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("marshal %s params: %w", method, err)
		}
		raw = b
	}

	ch := make(chan *Response, 1)
	c.pmu.Lock()
	if c.pending == nil {
		c.pmu.Unlock()
		return c.closedError()
	}
	c.pending[id] = ch
	c.pmu.Unlock()
	defer func() {
		c.pmu.Lock()
		delete(c.pending, id)
		c.pmu.Unlock()
	}()

	if err := c.writeJSON(Request{Type: TypeRequest, ID: id, Method: method, Params: raw}); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.closedError()
	case resp := <-ch:
		if resp == nil {
			return c.closedError()
		}
		if !resp.OK {
			if resp.Error != nil {
				return resp.Error
			}
			return fmt.Errorf("remote error from %s", method)
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	}
}

// NewStreamID allocates a stream id: odd on the CLI, even on the server.
func (c *Conn) NewStreamID() uint32 {
	c.smu.Lock()
	defer c.smu.Unlock()
	id := c.nextStream
	c.nextStream += 2
	return id
}

// RegisterStream installs the sink that receives DATA for id.
func (c *Conn) RegisterStream(id uint32, sink StreamSink) error {
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.streams == nil {
		return errors.New("connection closed")
	}
	if _, ok := c.streams[id]; ok {
		return fmt.Errorf("stream %d already registered", id)
	}
	c.streams[id] = sink
	return nil
}

// UnregisterStream removes a sink without closing it.
func (c *Conn) UnregisterStream(id uint32) {
	c.smu.Lock()
	delete(c.streams, id)
	c.smu.Unlock()
}

// SendData writes one DATA frame.
func (c *Conn) SendData(id uint32, p []byte) error {
	payload, err := DataPayload(id, p)
	if err != nil {
		return err
	}
	return c.writeFrame(TypeData, payload)
}

// SendEOF half-closes a stream from this side.
func (c *Conn) SendEOF(id uint32) error {
	payload, err := DataPayload(id, nil)
	if err != nil {
		return err
	}
	return c.writeFrame(TypeData, payload)
}

// Err returns the error that closed the connection, if any.
func (c *Conn) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.err
}

// Done is closed when the connection closes.
func (c *Conn) Done() <-chan struct{} {
	return c.done
}

// Context is cancelled when the connection closes.
func (c *Conn) Context() context.Context {
	return c.ctx
}

// Close tears down the connection and releases every stream.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		close(c.done)
		c.cancel()
		_ = c.nc.Close()

		c.pmu.Lock()
		pending := c.pending
		c.pending = nil
		c.pmu.Unlock()
		for _, ch := range pending {
			select {
			case ch <- &Response{Type: TypeResponse, OK: false, Error: NewError(CodeProtocol, "connection closed")}:
			default:
			}
		}

		c.smu.Lock()
		sinks := make([]StreamSink, 0, len(c.streams))
		for _, s := range c.streams {
			sinks = append(sinks, s)
		}
		c.streams = nil
		c.smu.Unlock()
		for _, s := range sinks {
			_ = s.Close()
		}

		if c.onClose != nil {
			c.onClose()
		}
	})
	return nil
}

func (c *Conn) fail(err error) {
	c.errMu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.errMu.Unlock()
	c.Close()
}

func (c *Conn) closedError() error {
	if err := c.Err(); err != nil {
		return err
	}
	return errors.New("connection closed")
}

func (c *Conn) readFrame() (uint16, []byte, error) {
	var hdr [secure.LengthSize]byte
	if _, err := io.ReadFull(c.nc, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint16(hdr[:]))
	if n == 0 || n%secure.BlockSize != 0 || n > secure.MaxCiphertext {
		return 0, nil, fmt.Errorf("%w: invalid ciphertext length %d", ErrFrame, n)
	}
	blob := make([]byte, secure.LengthSize+n)
	copy(blob, hdr[:])
	if _, err := io.ReadFull(c.nc, blob[secure.LengthSize:]); err != nil {
		return 0, nil, err
	}
	plain, err := secure.Decrypt(c.key, blob)
	if err != nil {
		return 0, nil, err
	}
	return DecodeFrame(plain)
}

func (c *Conn) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal control message: %w", err)
	}
	return c.writeFrame(TypeCtrl, b)
}

func (c *Conn) writeFrame(typ uint16, payload []byte) error {
	plain, err := EncodeFrame(typ, payload)
	if err != nil {
		return err
	}
	blob, err := secure.Encrypt(c.key, plain)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	if c.werr != nil {
		err := c.werr
		c.wmu.Unlock()
		return err
	}
	err = writeFull(c.nc, blob)
	if err != nil {
		c.werr = err
	}
	c.wmu.Unlock()
	if err != nil {
		c.fail(err)
	}
	return err
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func (c *Conn) handleCtrl(payload []byte) error {
	var env struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return fmt.Errorf("%w: invalid control json: %v", ErrFrame, err)
	}
	switch env.Type {
	case TypeResponse:
		var resp Response
		if err := json.Unmarshal(payload, &resp); err != nil {
			return fmt.Errorf("%w: invalid response: %v", ErrFrame, err)
		}
		c.pmu.Lock()
		ch := c.pending[resp.ID]
		c.pmu.Unlock()
		if ch != nil {
			select {
			case ch <- &resp:
			default:
			}
		}
		return nil
	case TypeRequest:
		var req Request
		if err := json.Unmarshal(payload, &req); err != nil {
			return fmt.Errorf("%w: invalid request: %v", ErrFrame, err)
		}
		if c.handler == nil {
			c.reply(req.ID, nil, NewError(CodeUnknownMethod, "no handler for %q", req.Method))
			return nil
		}
		go func() {
			res, rerr := c.handler(c.ctx, req.Method, req.Params)
			c.reply(req.ID, res, rerr)
		}()
		return nil
	default:
		return fmt.Errorf("%w: unknown message type %q", ErrFrame, env.Type)
	}
}

func (c *Conn) reply(id uint32, result any, rerr *Error) {
	resp := Response{Type: TypeResponse, ID: id, OK: rerr == nil}
	if rerr != nil {
		resp.Error = rerr
	} else if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			resp.OK = false
			resp.Error = NewError(CodeInternal, "encode result: %v", err)
		} else {
			resp.Result = b
		}
	}
	if err := c.writeJSON(resp); err != nil {
		c.log.Debug("write response failed", "err", err)
	}
}

func (c *Conn) handleData(payload []byte) error {
	id, data, err := ParseData(payload)
	if err != nil {
		return err
	}
	c.smu.Lock()
	sink := c.streams[id]
	c.smu.Unlock()
	if sink == nil {
		return fmt.Errorf("%w: data for unregistered stream %d", ErrFrame, id)
	}
	if len(data) == 0 {
		if err := sink.CloseWrite(); err != nil {
			c.dropStream(id)
			return fmt.Errorf("stream %d close-write: %w", id, err)
		}
		return nil
	}
	if err := sink.Data(data); err != nil {
		c.dropStream(id)
		return fmt.Errorf("stream %d write: %w", id, err)
	}
	return nil
}

func (c *Conn) dropStream(id uint32) {
	c.smu.Lock()
	delete(c.streams, id)
	c.smu.Unlock()
}
