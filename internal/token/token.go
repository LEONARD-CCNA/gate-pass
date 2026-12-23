// Package token makes and checks the codes inside tickets' QR images.
//
// A code is a ticket's random id followed by a keyed signature of it, so nobody can
// make up a ticket without the key, and a forged one is turned away without even
// looking in the database.
package token

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

const (
	idSize  = 10 // 80 random bits
	sigSize = 10 // 80-bit signature: guessing one takes far more tries than a door allows
	// Prefix marks a code as one of ours, so that a scanned menu or payment code gets a clear answer.
	Prefix = "GP1"
)

// ErrInvalid means the code was not made with this key, or was mistyped.
var ErrInvalid = errors.New("not a valid ticket code")

// No padding, and all in capitals with digits, which QR images store compactly.
var enc = base32.StdEncoding.WithPadding(base32.NoPadding)

// Signer makes and checks codes with one secret key.
type Signer struct{ key []byte }

// New makes a signer. The key must be at least 32 bytes.
func New(key []byte) (*Signer, error) {
	if len(key) < 32 {
		return nil, errors.New("the signing key is too short")
	}
	return &Signer{key}, nil
}

// LoadOrCreateKey reads the key file, making it the first time. Losing the file
// makes every ticket already sent out invalid, so back it up with the database.
func LoadOrCreateKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		return b, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(key); err != nil {
		f.Close()
		return nil, err
	}
	return key, f.Close()
}

// MAC signs any data for a purpose. Two purposes never share signatures, so a
// ticket code can't be passed off as a sign-in cookie.
func (s *Signer) MAC(purpose string, data []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	fmt.Fprintf(m, "%d:%s:", len(purpose), purpose)
	m.Write(data)
	return m.Sum(nil)
}

// NewID makes a random ticket id.
func NewID() string {
	b := make([]byte, idSize)
	_, _ = rand.Read(b) // never fails on supported systems
	return enc.EncodeToString(b)
}

// Code is the text in the ticket's QR image.
func (s *Signer) Code(id string) string {
	return Prefix + id + enc.EncodeToString(s.MAC("ticket", []byte(id))[:sigSize])
}

// ID checks a code and returns the ticket's id. Spaces, dashes and small letters
// are fine, for codes that are typed in by hand.
func (s *Signer) ID(code string) (string, error) {
	code = strings.NewReplacer(" ", "", "-", "", "\t", "", "\r", "", "\n", "").Replace(strings.ToUpper(code))
	body, ok := strings.CutPrefix(code, Prefix)
	const n = idSize * 8 / 5
	if !ok || len(body) != n+sigSize*8/5 {
		return "", ErrInvalid
	}
	id := body[:n]
	if !hmac.Equal([]byte(code), []byte(s.Code(id))) {
		return "", ErrInvalid
	}
	return id, nil
}

// Spaced splits a code into groups of four for printing under the QR image.
func Spaced(code string) string {
	var b strings.Builder
	for i, c := range code {
		if i >= len(Prefix) && (i-len(Prefix))%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(c)
	}
	return b.String()
}
