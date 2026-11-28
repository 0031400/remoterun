package secure

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

// TestPythonVectors locks the primitives to the reference Python
// implementation. testdata/python_vectors.json was produced by
// recon.crypto.seal() from D:\file\python\recon (pycryptodome).
func TestPythonVectors(t *testing.T) {
	data, err := os.ReadFile("testdata/python_vectors.json")
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var file struct {
		Cases []struct {
			PSK      string `json:"psk"`
			Name     string `json:"name"`
			PlainHex string `json:"plain_hex"`
			KeyHex   string `json:"key_hex"`
			WireHex  string `json:"wire_hex"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no vectors")
	}

	const frameType = 0x66F0 // the reference seals with the CTRL type prefix
	for _, tc := range file.Cases {
		t.Run(tc.PSK+"/"+tc.Name, func(t *testing.T) {
			wantKey, err := hex.DecodeString(tc.KeyHex)
			if err != nil {
				t.Fatal(err)
			}
			if got := DeriveKey(tc.PSK); !bytes.Equal(got, wantKey) {
				t.Fatalf("key = %x, want %x", got, wantKey)
			}

			payload, err := hex.DecodeString(tc.PlainHex)
			if err != nil {
				t.Fatal(err)
			}
			plain := make([]byte, 2+len(payload))
			binary.BigEndian.PutUint16(plain, frameType)
			copy(plain[2:], payload)

			wantWire, err := hex.DecodeString(tc.WireHex)
			if err != nil {
				t.Fatal(err)
			}
			gotWire, err := Encrypt(wantKey, plain)
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			if !bytes.Equal(gotWire, wantWire) {
				t.Fatalf("wire mismatch\n got %x\nwant %x", gotWire, wantWire)
			}

			gotPlain, err := Decrypt(wantKey, wantWire)
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if !bytes.Equal(gotPlain, plain) {
				t.Fatal("decrypt mismatch")
			}
		})
	}
}
