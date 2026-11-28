// Package secure implements the encryption primitives used on the wire.
//
// The scheme mirrors the reference Python project (recon/frit):
//
//	key        = SHA-256(psk)[:16]                    (AES-128)
//	plaintext  = [2-byte BE frame type][payload]
//	ciphertext = AES-128-ECB(PKCS#7(plaintext))
//	wire       = [2-byte BE ciphertext length][ciphertext]
//
// It is deliberately simple: no IV, no nonce, no MAC. The user asked to copy
// the reference primitives, so this package does exactly that. See the
// "Security notes" section of the README before exposing a server to the
// public internet.
package secure

import (
	"crypto/aes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// BlockSize is the AES block size.
	BlockSize = aes.BlockSize
	// KeySize is the derived key length (AES-128).
	KeySize = 16
	// LengthSize is the big-endian ciphertext length prefix.
	LengthSize = 2
	// MaxCiphertext is the largest ciphertext one frame can carry: the
	// largest multiple of BlockSize that fits in a uint16 length.
	MaxCiphertext = 0xFFFF - (0xFFFF % BlockSize) // 65520
	// MaxPlaintext is the largest plaintext that fits one frame. PKCS#7
	// padding is at least one byte, so plaintext may be ciphertext-1.
	MaxPlaintext = MaxCiphertext - 1 // 65519
)

// ErrCrypto is the sentinel wrapped by every decryption failure.
var ErrCrypto = errors.New("secure: invalid frame")

// DeriveKey turns the pre-shared key string into a fixed 16-byte AES-128 key.
func DeriveKey(psk string) []byte {
	sum := sha256.Sum256([]byte(psk))
	key := make([]byte, KeySize)
	copy(key, sum[:KeySize])
	return key
}

// Encrypt encrypts a plaintext body and returns
// [2-byte BE ciphertext length][ciphertext].
func Encrypt(key, plaintext []byte) ([]byte, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("secure: key must be %d bytes, got %d", KeySize, len(key))
	}
	if len(plaintext) > MaxPlaintext {
		return nil, fmt.Errorf("secure: plaintext too large (%d > %d)", len(plaintext), MaxPlaintext)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secure: %w", err)
	}
	padded := pkcs7Pad(plaintext)
	out := make([]byte, LengthSize+len(padded))
	binary.BigEndian.PutUint16(out[:LengthSize], uint16(len(padded)))
	for i := 0; i < len(padded); i += BlockSize {
		block.Encrypt(out[LengthSize+i:LengthSize+i+BlockSize], padded[i:i+BlockSize])
	}
	return out, nil
}

// Decrypt decrypts [2-byte BE ciphertext length][ciphertext] and verifies
// the PKCS#7 padding.
func Decrypt(key, blob []byte) ([]byte, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("secure: key must be %d bytes, got %d", KeySize, len(key))
	}
	if len(blob) < LengthSize+BlockSize {
		return nil, fmt.Errorf("%w: frame too short (%d bytes)", ErrCrypto, len(blob))
	}
	n := int(binary.BigEndian.Uint16(blob[:LengthSize]))
	ciphertext := blob[LengthSize:]
	if n != len(ciphertext) {
		return nil, fmt.Errorf("%w: length prefix %d does not match %d bytes", ErrCrypto, n, len(ciphertext))
	}
	if n == 0 || n%BlockSize != 0 {
		return nil, fmt.Errorf("%w: invalid ciphertext length %d", ErrCrypto, n)
	}
	if n > MaxCiphertext {
		return nil, fmt.Errorf("%w: ciphertext too large (%d)", ErrCrypto, n)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secure: %w", err)
	}
	plain := make([]byte, n)
	for i := 0; i < n; i += BlockSize {
		block.Decrypt(plain[i:i+BlockSize], ciphertext[i:i+BlockSize])
	}
	return pkcs7Unpad(plain)
}

func pkcs7Pad(data []byte) []byte {
	pad := BlockSize - len(data)%BlockSize
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

func pkcs7Unpad(data []byte) ([]byte, error) {
	if len(data) == 0 || len(data)%BlockSize != 0 {
		return nil, fmt.Errorf("%w: invalid padded length %d", ErrCrypto, len(data))
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > BlockSize {
		return nil, fmt.Errorf("%w: invalid padding byte %d", ErrCrypto, pad)
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, fmt.Errorf("%w: inconsistent padding", ErrCrypto)
		}
	}
	return data[:len(data)-pad], nil
}
