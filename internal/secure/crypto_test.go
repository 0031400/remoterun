package secure

import (
	"bytes"
	"errors"
	"testing"
)

func TestDeriveKey(t *testing.T) {
	key := DeriveKey("test-psk")
	if len(key) != KeySize {
		t.Fatalf("key length = %d, want %d", len(key), KeySize)
	}
	// Fixed vector: SHA-256("test-psk")[:16]. Also cross-checked against the
	// reference Python implementation in vectors_test.go.
	want := []byte{0x3c, 0x1c, 0x5c, 0x1c, 0xdf, 0x43, 0x98, 0x42, 0xbe, 0x94, 0xca, 0x5b, 0x62, 0x44, 0x4c, 0x0c}
	if !bytes.Equal(key, want) {
		t.Fatalf("DeriveKey = %x, want %x", key, want)
	}
	if !bytes.Equal(DeriveKey("test-psk"), key) {
		t.Fatal("DeriveKey is not deterministic")
	}
}

func TestRoundTrip(t *testing.T) {
	key := DeriveKey("round-trip")
	for _, n := range []int{0, 1, 15, 16, 17, 100, 1024, MaxPlaintext} {
		plain := bytes.Repeat([]byte{byte(n)}, n)
		blob, err := Encrypt(key, plain)
		if err != nil {
			t.Fatalf("Encrypt(%d): %v", n, err)
		}
		if len(blob)%BlockSize != LengthSize%BlockSize && (len(blob)-LengthSize)%BlockSize != 0 {
			t.Fatalf("Encrypt(%d): ciphertext length %d not block aligned", n, len(blob)-LengthSize)
		}
		got, err := Decrypt(key, blob)
		if err != nil {
			t.Fatalf("Decrypt(%d): %v", n, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("round trip mismatch for %d bytes", n)
		}
	}
}

func TestEmptyPlaintextPadsToFullBlock(t *testing.T) {
	blob, err := Encrypt(DeriveKey("k"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(blob) != LengthSize+BlockSize {
		t.Fatalf("wire length = %d, want %d", len(blob), LengthSize+BlockSize)
	}
	got, err := Decrypt(DeriveKey("k"), blob)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("decrypted %d bytes, want 0", len(got))
	}
}

func TestTooLarge(t *testing.T) {
	if _, err := Encrypt(DeriveKey("k"), make([]byte, MaxPlaintext+1)); err == nil {
		t.Fatal("Encrypt accepted oversized plaintext")
	}
}

func TestWrongKey(t *testing.T) {
	blob, err := Encrypt(DeriveKey("right"), []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(DeriveKey("wrong"), blob); !errors.Is(err, ErrCrypto) {
		t.Fatalf("Decrypt with wrong key: err = %v, want ErrCrypto", err)
	}
}

func TestTampered(t *testing.T) {
	blob, err := Encrypt(DeriveKey("k"), []byte("hello world, this is a test"))
	if err != nil {
		t.Fatal(err)
	}
	blob[len(blob)-1] ^= 0xff
	if _, err := Decrypt(DeriveKey("k"), blob); !errors.Is(err, ErrCrypto) {
		t.Fatalf("Decrypt of tampered frame: err = %v, want ErrCrypto", err)
	}
}

func TestMalformedBlobs(t *testing.T) {
	key := DeriveKey("k")
	blob, err := Encrypt(key, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"empty":        nil,
		"short":        blob[:3],
		"len mismatch": append([]byte{0x00, 0x40}, blob[2:]...),
		"zero length":  {0, 0},
	}
	for name, in := range cases {
		if _, err := Decrypt(key, in); !errors.Is(err, ErrCrypto) {
			t.Errorf("%s: err = %v, want ErrCrypto", name, err)
		}
	}
}

func TestTrailingCiphertextRejected(t *testing.T) {
	key := DeriveKey("k")
	blob, err := Encrypt(key, []byte("abc"))
	if err != nil {
		t.Fatal(err)
	}
	blob = append(blob, make([]byte, BlockSize)...)
	if _, err := Decrypt(key, blob); !errors.Is(err, ErrCrypto) {
		t.Fatalf("err = %v, want ErrCrypto", err)
	}
}
