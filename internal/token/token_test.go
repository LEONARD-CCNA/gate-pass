package token

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func signer(t *testing.T, b byte) *Signer {
	s, err := New(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoundTrip(t *testing.T) {
	s := signer(t, 1)
	id := NewID()
	code := s.Code(id)
	for _, c := range []string{code, strings.ToLower(code), Spaced(code), " " + code + "\r\n"} {
		if got, err := s.ID(c); err != nil || got != id {
			t.Errorf("%q: %q, %v", c, got, err)
		}
	}
	if len(code) != 35 || len(id) != 16 {
		t.Errorf("code %d and id %d characters", len(code), len(id))
	}
}

func TestEveryChangedCharacterIsCaught(t *testing.T) {
	s := signer(t, 1)
	code := s.Code(NewID())
	for i := range code {
		for _, c := range "A7" {
			if rune(code[i]) == c {
				continue
			}
			if _, err := s.ID(code[:i] + string(c) + code[i+1:]); err == nil {
				t.Fatalf("a change at %d went unnoticed", i)
			}
		}
	}
}

func TestRejects(t *testing.T) {
	s := signer(t, 1)
	for _, c := range []string{"", "GP1", "hello", signer(t, 2).Code(NewID()), s.Code(NewID()) + "A"} {
		if _, err := s.ID(c); err == nil {
			t.Errorf("accepted %q", c)
		}
	}
	if _, err := New([]byte("short")); err == nil {
		t.Error("accepted a short key")
	}
}

func TestPurposesDoNotMix(t *testing.T) {
	s := signer(t, 1)
	if bytes.Equal(s.MAC("a", []byte("bc")), s.MAC("ab", []byte("c"))) {
		t.Error("two purposes gave the same signature")
	}
}

func TestKeyFileIsKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	a, err := LoadOrCreateKey(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateKey(p)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("the key changed", err)
	}
	if i, _ := os.Stat(p); i.Mode().Perm()&0o077 != 0 {
		t.Errorf("others can read the key: %v", i.Mode())
	}
}
