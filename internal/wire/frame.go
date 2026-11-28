// Package wire implements the plaintext frame codec and the encrypted
// connection used by both the server and the CLI.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"

	"remoterun/internal/secure"
)

// Frame types (the same random constants the reference project uses).
const (
	TypeCtrl uint16 = 0x66F0
	TypeData uint16 = 0x04EB

	// TypeSize is the big-endian frame type prefix.
	TypeSize = 2
	// StreamIDSize is the big-endian stream id prefix of a DATA payload.
	StreamIDSize = 4

	// MaxPayload is the largest payload (bytes after the type prefix) that
	// still fits in one encrypted frame.
	MaxPayload = secure.MaxPlaintext - TypeSize
	// MaxChunk is the largest raw byte count inside one DATA frame.
	MaxChunk = MaxPayload - StreamIDSize
)

// ErrFrame is the sentinel wrapped by every framing failure.
var ErrFrame = errors.New("wire: invalid frame")

// EncodeFrame prepends the frame type to a payload.
func EncodeFrame(typ uint16, payload []byte) ([]byte, error) {
	if typ != TypeCtrl && typ != TypeData {
		return nil, fmt.Errorf("%w: unknown type %#04x", ErrFrame, typ)
	}
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("%w: payload too large (%d > %d)", ErrFrame, len(payload), MaxPayload)
	}
	out := make([]byte, TypeSize+len(payload))
	binary.BigEndian.PutUint16(out[:TypeSize], typ)
	copy(out[TypeSize:], payload)
	return out, nil
}

// DecodeFrame splits a plaintext frame into its type and payload.
func DecodeFrame(plain []byte) (uint16, []byte, error) {
	if len(plain) < TypeSize {
		return 0, nil, fmt.Errorf("%w: frame too short (%d bytes)", ErrFrame, len(plain))
	}
	typ := binary.BigEndian.Uint16(plain[:TypeSize])
	if typ != TypeCtrl && typ != TypeData {
		return 0, nil, fmt.Errorf("%w: unknown type %#04x", ErrFrame, typ)
	}
	return typ, plain[TypeSize:], nil
}

// DataPayload builds the payload of a DATA frame: stream id + bytes.
func DataPayload(streamID uint32, data []byte) ([]byte, error) {
	if len(data) > MaxChunk {
		return nil, fmt.Errorf("%w: chunk too large (%d > %d)", ErrFrame, len(data), MaxChunk)
	}
	out := make([]byte, StreamIDSize+len(data))
	binary.BigEndian.PutUint32(out[:StreamIDSize], streamID)
	copy(out[StreamIDSize:], data)
	return out, nil
}

// ParseData splits a DATA payload into its stream id and bytes.
func ParseData(payload []byte) (uint32, []byte, error) {
	if len(payload) < StreamIDSize {
		return 0, nil, fmt.Errorf("%w: data payload too short (%d bytes)", ErrFrame, len(payload))
	}
	return binary.BigEndian.Uint32(payload[:StreamIDSize]), payload[StreamIDSize:], nil
}
