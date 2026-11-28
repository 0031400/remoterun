package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"remoterun/internal/wire"
)

const downloadChunk = 61440

// ---------------------------------------------------------------- uploads

type uploadSession struct {
	cc       *connState
	id       uint32
	target   string
	part     string
	f        *os.File
	hasher   hash.Hash
	received int64
	total    int64
	max      int64
	mu       sync.Mutex
	done     bool
}

func (u *uploadSession) Data(p []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done {
		return errors.New("upload is closed")
	}
	if u.received+int64(len(p)) > u.total {
		return fmt.Errorf("received more than the declared %d bytes", u.total)
	}
	if u.max > 0 && u.received+int64(len(p)) > u.max {
		return fmt.Errorf("transfer exceeds max_transfer_bytes (%d)", u.max)
	}
	n, err := u.f.Write(p)
	if err != nil {
		return err
	}
	_, _ = u.hasher.Write(p[:n])
	u.received += int64(n)
	return nil
}

func (u *uploadSession) CloseWrite() error { return nil }

func (u *uploadSession) Close() error {
	u.abort()
	return nil
}

func (u *uploadSession) abort() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.abortLocked()
}

func (u *uploadSession) abortLocked() {
	if u.done {
		return
	}
	u.done = true
	if u.f != nil {
		_ = u.f.Close()
	}
	if u.part != "" {
		_ = os.Remove(u.part)
	}
	u.cc.conn.UnregisterStream(u.id)
}

func (u *uploadSession) finish(p wire.UploadFinishParams) (wire.UploadFinishResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.done {
		return wire.UploadFinishResult{}, errors.New("upload is closed")
	}
	if p.TotalSize != u.total {
		return wire.UploadFinishResult{}, fmt.Errorf("size mismatch: client declared %d, server expected %d", p.TotalSize, u.total)
	}
	if u.received != u.total {
		return wire.UploadFinishResult{}, fmt.Errorf("incomplete upload: %d of %d bytes", u.received, u.total)
	}
	sum := hex.EncodeToString(u.hasher.Sum(nil))
	if !strings.EqualFold(sum, p.SHA256) {
		u.abortLocked()
		return wire.UploadFinishResult{}, fmt.Errorf("sha256 mismatch: server computed %s", sum)
	}
	if err := u.f.Sync(); err != nil {
		u.abortLocked()
		return wire.UploadFinishResult{}, fmt.Errorf("sync: %w", err)
	}
	if err := u.f.Close(); err != nil {
		u.abortLocked()
		return wire.UploadFinishResult{}, fmt.Errorf("close: %w", err)
	}
	u.done = true
	if err := os.Rename(u.part, u.target); err != nil {
		_ = os.Remove(u.part)
		return wire.UploadFinishResult{}, fmt.Errorf("rename: %w", err)
	}
	u.cc.conn.UnregisterStream(u.id)
	return wire.UploadFinishResult{Path: u.target, Size: u.received, SHA256: sum}, nil
}

func (cc *connState) uploadBegin(raw json.RawMessage) (any, *wire.Error) {
	var p wire.UploadBeginParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	if p.ID == 0 {
		return nil, wire.NewError(wire.CodeBadRequest, "id is required")
	}
	if p.TotalSize < 0 {
		return nil, wire.NewError(wire.CodeBadRequest, "total_size must be >= 0")
	}
	set := cc.srv.cfg.Settings
	if p.TotalSize > set.MaxTransferBytes {
		return nil, wire.NewError(wire.CodeTooLarge, "file is %d bytes, limit is %d", p.TotalSize, set.MaxTransferBytes)
	}
	target, err := cc.srv.resolvePath(p.Path)
	if err != nil {
		return nil, pathError(err)
	}
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return nil, wire.NewError(wire.CodePathIsDir, "%s is a directory", target)
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, pathError(err)
	}
	part := filepath.Join(dir, "."+filepath.Base(target)+".part")

	var offset int64
	if p.Resume {
		if fi, err := os.Stat(part); err == nil {
			offset = fi.Size()
			if offset > p.TotalSize {
				offset = 0
				_ = os.Remove(part)
			}
		}
	} else {
		_ = os.Remove(part)
	}

	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, pathError(err)
	}
	if err := f.Truncate(offset); err != nil {
		_ = f.Close()
		_ = os.Remove(part)
		return nil, pathError(err)
	}
	hasher := sha256.New()
	if offset > 0 {
		if _, err := io.CopyN(hasher, f, offset); err != nil {
			_ = f.Close()
			_ = os.Remove(part)
			return nil, wire.NewError(wire.CodeTransferFailed, "read partial upload: %v", err)
		}
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		_ = f.Close()
		_ = os.Remove(part)
		return nil, pathError(err)
	}

	sess := &uploadSession{
		cc:       cc,
		id:       p.ID,
		target:   target,
		part:     part,
		f:        f,
		hasher:   hasher,
		total:    p.TotalSize,
		max:      set.MaxTransferBytes,
		received: offset,
	}
	cc.mu.Lock()
	if _, busy := cc.uploads[p.ID]; busy {
		cc.mu.Unlock()
		_ = f.Close()
		return nil, wire.NewError(wire.CodeBusy, "upload %d is already open", p.ID)
	}
	cc.uploads[p.ID] = sess
	cc.mu.Unlock()
	if err := cc.conn.RegisterStream(p.ID, sess); err != nil {
		cc.mu.Lock()
		delete(cc.uploads, p.ID)
		cc.mu.Unlock()
		_ = f.Close()
		return nil, wire.NewError(wire.CodeInternal, "%v", err)
	}
	return wire.UploadBeginResult{ID: p.ID, Offset: offset}, nil
}

func (cc *connState) takeUpload(id uint32) *uploadSession {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	s := cc.uploads[id]
	delete(cc.uploads, id)
	return s
}

func (cc *connState) uploadFinish(raw json.RawMessage) (any, *wire.Error) {
	var p wire.UploadFinishParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	sess := cc.takeUpload(p.ID)
	if sess == nil {
		return nil, wire.NewError(wire.CodeNotFound, "no upload %d", p.ID)
	}
	res, err := sess.finish(p)
	if err != nil {
		return nil, wire.NewError(wire.CodeTransferFailed, "%v", err)
	}
	return res, nil
}

func (cc *connState) uploadAbort(raw json.RawMessage) (any, *wire.Error) {
	var p wire.StreamIDParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	if sess := cc.takeUpload(p.ID); sess != nil {
		sess.abort()
	}
	return struct{}{}, nil
}

// -------------------------------------------------------------- downloads

type downloadSession struct {
	cc      *connState
	id      uint32
	path    string
	f       *os.File
	total   int64
	mu      sync.Mutex
	started bool
	closed  bool
}

func (d *downloadSession) close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	f := d.f
	d.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

func (cc *connState) downloadBegin(raw json.RawMessage) (any, *wire.Error) {
	var p wire.DownloadBeginParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	target, err := cc.srv.resolvePath(p.Path)
	if err != nil {
		return nil, pathError(err)
	}
	f, err := os.Open(target)
	if err != nil {
		return nil, pathError(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, pathError(err)
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, wire.NewError(wire.CodePathIsDir, "%s is a directory", target)
	}
	set := cc.srv.cfg.Settings
	if info.Size() > set.MaxTransferBytes {
		_ = f.Close()
		return nil, wire.NewError(wire.CodeTooLarge, "file is %d bytes, limit is %d", info.Size(), set.MaxTransferBytes)
	}
	if p.Offset < 0 || p.Offset > info.Size() {
		_ = f.Close()
		return nil, wire.NewError(wire.CodeBadRequest, "offset %d is outside 0..%d", p.Offset, info.Size())
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		_ = f.Close()
		return nil, wire.NewError(wire.CodeTransferFailed, "hash file: %v", err)
	}
	if _, err := f.Seek(p.Offset, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, pathError(err)
	}
	id := cc.conn.NewStreamID()
	sess := &downloadSession{cc: cc, id: id, path: target, f: f, total: info.Size()}
	cc.mu.Lock()
	cc.downloads[id] = sess
	cc.mu.Unlock()
	return wire.DownloadBeginResult{
		ID:        id,
		TotalSize: info.Size(),
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
		ChunkSize: downloadChunk,
	}, nil
}

func (cc *connState) downloadStart(raw json.RawMessage) (any, *wire.Error) {
	var p wire.StreamIDParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	cc.mu.Lock()
	sess := cc.downloads[p.ID]
	cc.mu.Unlock()
	if sess == nil {
		return nil, wire.NewError(wire.CodeNotFound, "no download %d", p.ID)
	}
	sess.mu.Lock()
	if sess.started {
		sess.mu.Unlock()
		return nil, wire.NewError(wire.CodeBusy, "download %d already started", p.ID)
	}
	sess.started = true
	sess.mu.Unlock()
	go sess.stream()
	return struct{}{}, nil
}

func (d *downloadSession) stream() {
	buf := make([]byte, downloadChunk)
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		f := d.f
		d.mu.Unlock()

		n, err := f.Read(buf)
		if n > 0 {
			if werr := d.cc.conn.SendData(d.id, buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				d.cc.srv.log.Debug("download read failed", "path", d.path, "err", err)
			}
			_ = d.cc.conn.SendEOF(d.id)
			return
		}
	}
}

func (cc *connState) downloadFinish(raw json.RawMessage, abort bool) (any, *wire.Error) {
	var p wire.StreamIDParams
	if e := decodeParams(raw, &p); e != nil {
		return nil, e
	}
	cc.mu.Lock()
	sess := cc.downloads[p.ID]
	delete(cc.downloads, p.ID)
	cc.mu.Unlock()
	if sess == nil {
		return nil, wire.NewError(wire.CodeNotFound, "no download %d", p.ID)
	}
	sess.close()
	if abort {
		return struct{}{}, nil
	}
	return wire.DownloadFinishResult{OK: true}, nil
}
