// Package seal encrypts item contents at rest and computes keyed hashes
// for dedup. Both keys derive from one master key.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// KeySize is the master key length in bytes.
const KeySize = 32

const (
	version   byte = 0x01
	nonceSize      = 12
)

// ErrOpen means a sealed blob could not be opened: wrong key, wrong
// additional data, or damaged data.
var ErrOpen = errors.New("seal: cannot open sealed data")

// Sealer seals and opens blobs and computes MACs.
type Sealer struct {
	aead   cipher.AEAD
	macKey []byte
}

// LoadKeyFile reads a master key file: 32 bytes, base64 encoded, with
// optional surrounding whitespace.
func LoadKeyFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("key file %s: not base64: %w", path, err)
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("key file %s: decodes to %d bytes, want %d", path, len(key), KeySize)
	}
	return key, nil
}

// New derives the encryption and MAC keys from master with HKDF-SHA256.
func New(master []byte) (*Sealer, error) {
	if len(master) != KeySize {
		return nil, fmt.Errorf("seal: master key is %d bytes, want %d", len(master), KeySize)
	}
	encKey, err := hkdf.Key(sha256.New, master, nil, "beclip v1 encrypt", 32)
	if err != nil {
		return nil, err
	}
	macKey, err := hkdf.Key(sha256.New, master, nil, "beclip v1 mac", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead, macKey: macKey}, nil
}

// Seal encrypts plaintext bound to aad. The result is
// version byte || 12-byte random nonce || AES-256-GCM ciphertext, and the
// GCM additional data is version byte || aad.
func (s *Sealer) Seal(plaintext, aad []byte) []byte {
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+s.aead.Overhead())
	out[0] = version
	rand.Read(out[1 : 1+nonceSize]) // crypto/rand.Read never fails
	return s.aead.Seal(out, out[1:1+nonceSize], plaintext, versioned(aad))
}

func versioned(aad []byte) []byte {
	return append([]byte{version}, aad...)
}

// Open decrypts a blob made by Seal with the same aad. Any mismatch
// returns ErrOpen and no plaintext.
func (s *Sealer) Open(blob, aad []byte) ([]byte, error) {
	if len(blob) < 1+nonceSize+s.aead.Overhead() || blob[0] != version {
		return nil, ErrOpen
	}
	pt, err := s.aead.Open(nil, blob[1:1+nonceSize], blob[1+nonceSize:], versioned(aad))
	if err != nil {
		return nil, ErrOpen
	}
	return pt, nil
}

// MAC returns HMAC-SHA256 of msg under the derived MAC key.
func (s *Sealer) MAC(msg []byte) []byte {
	h := hmac.New(sha256.New, s.macKey)
	h.Write(msg)
	return h.Sum(nil)
}
