package seal

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func key(b byte) []byte { return bytes.Repeat([]byte{b}, KeySize) }

func mustNew(t testing.TB, k []byte) *Sealer {
	t.Helper()
	s, err := New(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoundTripProperty(t *testing.T) {
	s := mustNew(t, key(1))
	rapid.Check(t, func(rt *rapid.T) {
		pt := rapid.SliceOf(rapid.Byte()).Draw(rt, "plaintext")
		aad := rapid.SliceOf(rapid.Byte()).Draw(rt, "aad")
		got, err := s.Open(s.Seal(pt, aad), aad)
		if err != nil {
			rt.Fatal(err)
		}
		if !bytes.Equal(got, pt) {
			rt.Fatalf("got %x, want %x", got, pt)
		}
	})
}

func TestSealIsRandomized(t *testing.T) {
	s := mustNew(t, key(1))
	a, b := s.Seal([]byte("same"), nil), s.Seal([]byte("same"), nil)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of the same plaintext are equal")
	}
	if a[0] != 0x01 || len(a) != 1+12+4+16 {
		t.Fatalf("layout: version %#x, len %d", a[0], len(a))
	}
}

func TestOpenFailures(t *testing.T) {
	s := mustNew(t, key(1))
	other := mustNew(t, key(2))
	aad := []byte("item-1|user-1")
	blob := s.Seal([]byte("secret"), aad)

	flipped := bytes.Clone(blob)
	flipped[len(flipped)-1] ^= 1
	badVersion := bytes.Clone(blob)
	badVersion[0] = 0x02

	cases := map[string]struct {
		s    *Sealer
		blob []byte
		aad  []byte
	}{
		"wrong key":       {other, blob, aad},
		"other item id":   {s, blob, []byte("item-2|user-1")},
		"other user id":   {s, blob, []byte("item-1|user-2")},
		"truncated":       {s, blob[:len(blob)-1], aad},
		"too short":       {s, blob[:10], aad},
		"empty":           {s, nil, aad},
		"flipped bit":     {s, flipped, aad},
		"unknown version": {s, badVersion, aad},
	}
	for name, c := range cases {
		pt, err := c.s.Open(c.blob, c.aad)
		if !errors.Is(err, ErrOpen) || pt != nil {
			t.Errorf("%s: got %q, %v; want nil, ErrOpen", name, pt, err)
		}
	}
}

func TestMAC(t *testing.T) {
	a, b := mustNew(t, key(1)), mustNew(t, key(2))
	m1, m2 := a.MAC([]byte("text\x00hello")), a.MAC([]byte("text\x00hello"))
	if !bytes.Equal(m1, m2) || len(m1) != 32 {
		t.Fatalf("MAC not deterministic or wrong size: %x %x", m1, m2)
	}
	if bytes.Equal(m1, b.MAC([]byte("text\x00hello"))) {
		t.Fatal("MAC equal under different keys")
	}
	if bytes.Equal(m1, a.MAC([]byte("text\x00hellO"))) {
		t.Fatal("MAC equal for different messages")
	}
}

// The known answers below were checked against an independent
// implementation (Python hmac/hashlib HKDF and cryptography's AESGCM).
// They pin the on-disk format: key derivation, layout and additional data.
func TestKnownAnswers(t *testing.T) {
	s := mustNew(t, key(1))
	if got := hex.EncodeToString(s.MAC([]byte("text\x00hello"))); got != "78817cb9d5b83b3f6dd4336ca0ac6b25e58cc6447eaaf1687e0d12ac4bdfd211" {
		t.Errorf("MAC = %s", got)
	}
	blob, _ := hex.DecodeString("01b7a7c93ab4c8eb1c2991ab23e66c069fda16ad25cdd76c9ec8610cc0a43dcf42479e1f461197f8a3a2")
	pt, err := s.Open(blob, []byte("01J0000000000000000000000|1"))
	if err != nil || string(pt) != "hello, beclip" {
		t.Errorf("Open(known blob) = %q, %v", pt, err)
	}
}

func TestNewRejectsWrongKeySize(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		_, err := New(make([]byte, n))
		want := fmt.Sprintf("seal: master key is %d bytes, want 32", n)
		if err == nil || err.Error() != want {
			t.Errorf("New with %d bytes: %v, want %q", n, err, want)
		}
	}
}

func TestLoadKeyFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := base64.StdEncoding.EncodeToString(key(7))
	k, err := LoadKeyFile(write("good", good+"\n"))
	if err != nil || !bytes.Equal(k, key(7)) {
		t.Fatalf("good key: %x, %v", k, err)
	}

	cases := map[string]struct{ content, wantErr string }{
		"short":      {base64.StdEncoding.EncodeToString(key(7)[:16]), "decodes to 16 bytes, want 32"},
		"not base64": {"not base64 at all!", "not base64"},
		"empty":      {"", "decodes to 0 bytes, want 32"},
	}
	for name, c := range cases {
		_, err := LoadKeyFile(write(name, c.content))
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: error %v, want it to contain %q", name, err, c.wantErr)
		}
	}
	if _, err := LoadKeyFile(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
}
