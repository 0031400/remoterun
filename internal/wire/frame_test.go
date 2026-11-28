package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	for _, typ := range []uint16{TypeCtrl, TypeData} {
		payload := bytes.Repeat([]byte{0x42}, 100)
		frame, err := EncodeFrame(typ, payload)
		if err != nil {
			t.Fatalf("EncodeFrame: %v", err)
		}
		if len(frame) != TypeSize+len(payload) {
			t.Fatalf("frame length = %d", len(frame))
		}
		gotType, gotPayload, err := DecodeFrame(frame)
		if err != nil {
			t.Fatalf("DecodeFrame: %v", err)
		}
		if gotType != typ || !bytes.Equal(gotPayload, payload) {
			t.Fatal("round trip mismatch")
		}
	}
}

func TestFrameEmptyPayload(t *testing.T) {
	frame, err := EncodeFrame(TypeCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	typ, payload, err := DecodeFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if typ != TypeCtrl || len(payload) != 0 {
		t.Fatal("empty payload round trip failed")
	}
}

func TestFrameRejectsUnknownTypeAndOversize(t *testing.T) {
	if _, err := EncodeFrame(0x1234, nil); !errors.Is(err, ErrFrame) {
		t.Fatalf("unknown type: err = %v", err)
	}
	if _, err := EncodeFrame(TypeCtrl, make([]byte, MaxPayload+1)); !errors.Is(err, ErrFrame) {
		t.Fatalf("oversize: err = %v", err)
	}
	if _, _, err := DecodeFrame([]byte{0x01}); !errors.Is(err, ErrFrame) {
		t.Fatalf("short frame: err = %v", err)
	}
	var bad [TypeSize]byte
	binary.BigEndian.PutUint16(bad[:], 0x1234)
	if _, _, err := DecodeFrame(bad[:]); !errors.Is(err, ErrFrame) {
		t.Fatalf("bad type: err = %v", err)
	}
}

func TestDataPayload(t *testing.T) {
	data := bytes.Repeat([]byte{7}, 32)
	payload, err := DataPayload(0x01020304, data)
	if err != nil {
		t.Fatal(err)
	}
	id, got, err := ParseData(payload)
	if err != nil {
		t.Fatal(err)
	}
	if id != 0x01020304 || !bytes.Equal(got, data) {
		t.Fatal("data payload round trip mismatch")
	}

	eof, err := DataPayload(9, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, got, err = ParseData(eof)
	if err != nil || id != 9 || len(got) != 0 {
		t.Fatalf("EOF payload: id=%d len=%d err=%v", id, len(got), err)
	}

	if _, err := DataPayload(1, make([]byte, MaxChunk+1)); !errors.Is(err, ErrFrame) {
		t.Fatalf("oversize chunk: err = %v", err)
	}
}

func TestSizeMath(t *testing.T) {
	// 2 (type) + 4 (stream id) + MaxChunk must fit one plaintext frame.
	if TypeSize+StreamIDSize+MaxChunk != 65519 {
		t.Fatalf("max chunk math is off: got %d", TypeSize+StreamIDSize+MaxChunk)
	}
	// A full data frame must still encrypt.
	if MaxPayload > 65519-TypeSize {
		t.Fatalf("MaxPayload %d exceeds a single frame", MaxPayload)
	}
}
