package wire

import (
	"encoding/json"
	"fmt"
)

// Protocol version exchanged by hello.
const ProtoVersion = 1

// Request and response envelope types.
const (
	TypeRequest  = "req"
	TypeResponse = "res"
)

// Methods.
const (
	MethodHello = "hello"
	MethodPing  = "ping"
	MethodHost  = "host_info"
	MethodExec  = "exec"

	MethodUploadBegin  = "upload.begin"
	MethodUploadFinish = "upload.finish"
	MethodUploadAbort  = "upload.abort"

	MethodDownloadBegin  = "download.begin"
	MethodDownloadStart  = "download.start"
	MethodDownloadFinish = "download.finish"
	MethodDownloadAbort  = "download.abort"

	MethodFwdConnect = "fwd.connect"
	MethodFwdClose   = "fwd.close"
)

// Error codes.
const (
	CodeBadRequest       = "bad_request"
	CodeUnknownMethod    = "unknown_method"
	CodeNotReady         = "not_ready"
	CodeProtoMismatch    = "proto_mismatch"
	CodeNotFound         = "not_found"
	CodePermissionDenied = "permission_denied"
	CodePathIsDir        = "path_is_dir"
	CodePathNotDir       = "path_not_dir"
	CodeAlreadyExists    = "already_exists"
	CodeTooLarge         = "too_large"
	CodeBusy             = "busy"
	CodeExecFailed       = "exec_failed"
	CodeTransferFailed   = "transfer_failed"
	CodeForwardDenied    = "forward_denied"
	CodeForwardFailed    = "forward_failed"
	CodeInternal         = "internal"
	CodeProtocol         = "protocol_error"
)

// Request is a control (JSON-RPC style) request.
type Request struct {
	Type   string          `json:"type"`
	ID     uint32          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is the reply to a Request.
type Response struct {
	Type   string          `json:"type"`
	ID     uint32          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Error is a structured remote failure.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return "remote error"
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewError builds an *Error with a formatted message.
func NewError(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// HelloParams is sent first by the CLI.
type HelloParams struct {
	Proto  int    `json:"proto"`
	Client string `json:"client"`
}

// HelloResult describes the server after a successful handshake.
type HelloResult struct {
	Proto    int      `json:"proto"`
	Version  string   `json:"version"`
	OS       string   `json:"os"`
	Arch     string   `json:"arch"`
	Hostname string   `json:"hostname"`
	User     string   `json:"user"`
	Cwd      string   `json:"cwd"`
	Shells   []string `json:"shells"`
}

// PingParams and PingResult carry an opaque timestamp for RTT/keepalive.
type PingParams struct {
	T int64 `json:"t"`
}

// PingResult echoes the timestamp.
type PingResult struct {
	T int64 `json:"t"`
}

// HostInfoResult is the reply to host_info.
type HostInfoResult struct {
	OS            string   `json:"os"`
	OSVersion     string   `json:"os_version"`
	Arch          string   `json:"arch"`
	Hostname      string   `json:"hostname"`
	User          string   `json:"user"`
	Home          string   `json:"home"`
	Cwd           string   `json:"cwd"`
	Shells        []string `json:"shells"`
	GoVersion     string   `json:"go_version"`
	NumCPU        int      `json:"num_cpu"`
	UptimeSeconds int64    `json:"uptime_seconds"`
}

// ExecParams asks the server to run one command synchronously.
type ExecParams struct {
	Command string            `json:"command"`
	Shell   string            `json:"shell,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Stdin   string            `json:"stdin,omitempty"`
	Timeout int               `json:"timeout,omitempty"` // seconds
}

// ExecResult is the captured outcome of a command.
type ExecResult struct {
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMS int64  `json:"duration_ms"`
	Truncated  bool   `json:"truncated"`
	TimedOut   bool   `json:"timed_out"`
}

// UploadBeginParams opens an upload stream; the client owns the stream id.
type UploadBeginParams struct {
	ID        uint32 `json:"id"`
	Path      string `json:"path"`
	TotalSize int64  `json:"total_size"`
	Resume    bool   `json:"resume"`
	Mode      uint32 `json:"mode,omitempty"`
}

// UploadBeginResult reports where the client must resume from.
type UploadBeginResult struct {
	ID     uint32 `json:"id"`
	Offset int64  `json:"offset"`
}

// UploadFinishParams closes an upload and verifies it.
type UploadFinishParams struct {
	ID        uint32 `json:"id"`
	SHA256    string `json:"sha256"`
	TotalSize int64  `json:"total_size"`
}

// UploadFinishResult reports the committed file.
type UploadFinishResult struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// DownloadBeginParams opens a download; the server owns the stream id.
type DownloadBeginParams struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
}

// DownloadBeginResult describes the file about to be streamed.
type DownloadBeginResult struct {
	ID        uint32 `json:"id"`
	TotalSize int64  `json:"total_size"`
	SHA256    string `json:"sha256"`
	ChunkSize int    `json:"chunk_size"`
}

// DownloadStartParams tells the server the sink is ready.
type DownloadStartParams struct {
	ID uint32 `json:"id"`
}

// DownloadFinishParams closes a download.
type DownloadFinishParams struct {
	ID uint32 `json:"id"`
}

// DownloadFinishResult is the reply to download.finish.
type DownloadFinishResult struct {
	OK bool `json:"ok"`
}

// FwdConnectParams asks the server to dial a target for one stream.
type FwdConnectParams struct {
	ID   uint32 `json:"id"`
	Host string `json:"host"`
	Port int    `json:"port"`
}

// FwdConnectResult echoes the stream id.
type FwdConnectResult struct {
	ID uint32 `json:"id"`
}

// StreamIDParams addresses one stream or transfer by id.
type StreamIDParams struct {
	ID uint32 `json:"id"`
}
