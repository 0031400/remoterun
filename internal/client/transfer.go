package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"remoterun/internal/wire"
)

// PartSuffix is appended to the local path while a download is in flight.
const PartSuffix = ".part"

// Progress is called with the number of bytes done and the total size.
type Progress func(done, total int64)

// Put uploads local to remote. The server verifies the size and SHA-256 and
// renames the .part file into place atomically.
func (c *Client) Put(ctx context.Context, conn *wire.Conn, local, remote string, resume bool, progress Progress) (wire.UploadFinishResult, error) {
	var out wire.UploadFinishResult

	info, err := os.Stat(local)
	if err != nil {
		return out, fmt.Errorf("local file: %w", err)
	}
	if info.IsDir() {
		return out, fmt.Errorf("local path %s is a directory", local)
	}
	size := info.Size()

	id := conn.NewStreamID()
	var begin wire.UploadBeginResult
	if err := conn.Call(ctx, wire.MethodUploadBegin, wire.UploadBeginParams{
		ID:        id,
		Path:      remote,
		TotalSize: size,
		Resume:    resume,
	}, &begin); err != nil {
		return out, err
	}
	if begin.Offset < 0 || begin.Offset > size {
		abortUpload(conn, id)
		return out, fmt.Errorf("server asked to resume at %d of %d bytes", begin.Offset, size)
	}

	f, err := os.Open(local)
	if err != nil {
		abortUpload(conn, id)
		return out, fmt.Errorf("open local file: %w", err)
	}
	defer f.Close()

	hasher := sha256.New()
	if begin.Offset > 0 {
		if _, err := io.CopyN(hasher, f, begin.Offset); err != nil {
			abortUpload(conn, id)
			return out, fmt.Errorf("hash resumed prefix: %w", err)
		}
	}
	if _, err := f.Seek(begin.Offset, io.SeekStart); err != nil {
		abortUpload(conn, id)
		return out, fmt.Errorf("seek local file: %w", err)
	}

	buf := make([]byte, c.ChunkSize())
	done := begin.Offset
	for {
		select {
		case <-ctx.Done():
			abortUpload(conn, id)
			return out, ctx.Err()
		default:
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = hasher.Write(buf[:n])
			if err := conn.SendData(id, buf[:n]); err != nil {
				abortUpload(conn, id)
				return out, fmt.Errorf("upload data: %w", err)
			}
			done += int64(n)
			if progress != nil {
				progress(done, size)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			abortUpload(conn, id)
			return out, fmt.Errorf("read local file: %w", rerr)
		}
	}
	_ = conn.SendEOF(id)

	sum := hex.EncodeToString(hasher.Sum(nil))
	if err := conn.Call(ctx, wire.MethodUploadFinish, wire.UploadFinishParams{
		ID:        id,
		SHA256:    sum,
		TotalSize: size,
	}, &out); err != nil {
		return out, err
	}
	return out, nil
}

// Get downloads remote to local, verifying SHA-256 and renaming atomically.
func (c *Client) Get(ctx context.Context, conn *wire.Conn, remote, local string, resume bool, progress Progress) (wire.DownloadBeginResult, error) {
	var info wire.DownloadBeginResult

	part := local + PartSuffix
	var offset int64
	if resume {
		if fi, err := os.Stat(part); err == nil {
			offset = fi.Size()
		}
	}

	if err := conn.Call(ctx, wire.MethodDownloadBegin, wire.DownloadBeginParams{Path: remote, Offset: offset}, &info); err != nil && offset > 0 {
		// The partial file no longer matches the remote file: start over.
		_ = os.Remove(part)
		offset = 0
		err = conn.Call(ctx, wire.MethodDownloadBegin, wire.DownloadBeginParams{Path: remote}, &info)
		if err != nil {
			return info, err
		}
	} else if err != nil {
		return info, err
	}

	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("create local directory: %w", err)
	}
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("open local part: %w", err)
	}
	cleanupFile := func() { _ = f.Close() }

	if err := f.Truncate(offset); err != nil {
		cleanupFile()
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("truncate local part: %w", err)
	}
	hasher := sha256.New()
	if offset > 0 {
		if _, err := io.CopyN(hasher, f, offset); err != nil {
			cleanupFile()
			abortDownload(conn, info.ID)
			return info, fmt.Errorf("hash resumed prefix: %w", err)
		}
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		cleanupFile()
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("seek local part: %w", err)
	}

	sink := &downloadSink{
		f:        f,
		hasher:   hasher,
		base:     offset,
		total:    info.TotalSize,
		progress: progress,
		done:     make(chan struct{}),
	}
	if err := conn.RegisterStream(info.ID, sink); err != nil {
		cleanupFile()
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("register stream: %w", err)
	}
	defer conn.UnregisterStream(info.ID)

	if err := conn.Call(ctx, wire.MethodDownloadStart, wire.StreamIDParams{ID: info.ID}, nil); err != nil {
		cleanupFile()
		abortDownload(conn, info.ID)
		return info, err
	}

	select {
	case <-sink.done:
	case <-ctx.Done():
		cleanupFile()
		abortDownload(conn, info.ID)
		return info, ctx.Err()
	case <-conn.Done():
		cleanupFile()
		return info, fmt.Errorf("connection lost during download: %v", conn.Err())
	}

	if err := f.Sync(); err != nil {
		cleanupFile()
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("sync local part: %w", err)
	}
	if err := f.Close(); err != nil {
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("close local part: %w", err)
	}

	written := sink.Written()
	if offset+written != info.TotalSize {
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("size mismatch: got %d of %d bytes", offset+written, info.TotalSize)
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if sum != info.SHA256 {
		_ = os.Remove(part)
		abortDownload(conn, info.ID)
		return info, fmt.Errorf("sha256 mismatch: got %s, want %s", sum, info.SHA256)
	}
	if err := conn.Call(ctx, wire.MethodDownloadFinish, wire.StreamIDParams{ID: info.ID}, nil); err != nil {
		return info, err
	}
	if err := os.Rename(part, local); err != nil {
		return info, fmt.Errorf("rename: %w", err)
	}
	return info, nil
}

func abortUpload(conn *wire.Conn, id uint32) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Call(ctx, wire.MethodUploadAbort, wire.StreamIDParams{ID: id}, nil)
}

func abortDownload(conn *wire.Conn, id uint32) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Call(ctx, wire.MethodDownloadAbort, wire.StreamIDParams{ID: id}, nil)
}

type downloadSink struct {
	f        *os.File
	hasher   hash.Hash
	base     int64
	total    int64
	progress Progress
	done     chan struct{}
	once     sync.Once

	mu      sync.Mutex
	written int64
	closed  bool
}

func (s *downloadSink) Data(p []byte) error {
	n, err := s.f.Write(p)
	if n > 0 {
		s.mu.Lock()
		_, _ = s.hasher.Write(p[:n])
		s.written += int64(n)
		written := s.written
		s.mu.Unlock()
		if s.progress != nil {
			s.progress(s.base+written, s.total)
		}
	}
	return err
}

func (s *downloadSink) CloseWrite() error {
	s.signal()
	return nil
}

func (s *downloadSink) Close() error {
	s.signal()
	return nil
}

func (s *downloadSink) signal() {
	s.once.Do(func() { close(s.done) })
}

// Written returns how many bytes this process wrote.
func (s *downloadSink) Written() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.written
}
