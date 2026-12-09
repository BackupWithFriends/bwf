// Package household holds the household key and what is derived from it
// (contracts §19.2): every backup set's restic password, and the recovery
// sheet, the human-transcribable form of the key.
//
// The household key is 32 random bytes made once per box. Anyone with the
// key and a copy of a set's repository can read that set, so the key is
// handled like the other secrets: the Key type prints a placeholder on
// every path (String, Format, LogValue, MarshalText), there is no
// UnmarshalText, and the key's own bytes only come out of Secret (for the
// state file) and Sheet (for the one local API answer that shows it).
//
// This package does no I/O and keeps no state.
package household

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/backupwithfriends/bwf/internal/state"
)

// KeySize is the household key's length in bytes.
const KeySize = 32

// redactedKey is what a Key prints as.
const redactedKey = "(household key)"

// setPasswordSalt is the HKDF salt of the set passwords (contracts
// §19.2.2). The per-set input travels in HKDF's info, so the salt carries
// the domain separation.
const setPasswordSalt = "bwf/v1/set-password"

// Key is the household key. It follows the contracts §0.3 pattern: String,
// Format, LogValue and MarshalText give "(household key)"; there is no
// UnmarshalText.
type Key [KeySize]byte

// NewKey returns a new random household key.
func NewKey() (Key, error) {
	var k Key
	if _, err := rand.Read(k[:]); err != nil {
		return Key{}, fmt.Errorf("household: read random key: %w", err)
	}
	return k, nil
}

// ParseKey parses the state file's form (Secret). Its errors never contain
// the input.
func ParseKey(s state.SecretString) (Key, error) {
	b, err := base64.StdEncoding.DecodeString(s.Reveal())
	if err != nil {
		return Key{}, errors.New("household: the household key is not valid base64")
	}
	if len(b) != KeySize {
		return Key{}, fmt.Errorf("household: the household key is %d bytes, want %d", len(b), KeySize)
	}
	var k Key
	copy(k[:], b)
	return k, nil
}

// Secret returns the key as standard base64 with padding, the form kept in
// state.json (recovery.household_key).
//
// WARNING: this is the secret itself. Only call it where the key must be
// stored, never for logging or display.
func (k Key) Secret() state.SecretString {
	return state.SecretString(base64.StdEncoding.EncodeToString(k[:]))
}

// IsZero reports whether k is unset.
func (k Key) IsZero() bool { return k == Key{} }

// String returns a placeholder, never the key.
func (k Key) String() string { return redactedKey }

// Format prints the placeholder for every verb (%v, %x, %d, %#v, ...).
func (k Key) Format(f fmt.State, verb rune) { io.WriteString(f, redactedKey) }

// LogValue makes slog record the placeholder.
func (k Key) LogValue() slog.Value { return slog.StringValue(redactedKey) }

// MarshalText returns the placeholder so encoding/json never writes the key.
func (k Key) MarshalText() ([]byte, error) { return []byte(redactedKey), nil }

// ValidSetID reports whether id is a set id: 32 lowercase hex characters
// (16 bytes, contracts §19.1).
func ValidSetID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// SetPassword derives a set's restic password (contracts §19.2.2):
//
//	okm      = HKDF-SHA256(ikm = k, salt = "bwf/v1/set-password",
//	                       info = the set id's 16 raw bytes, length = 32)
//	password = base64url(okm) without padding (43 characters)
//
// The password is never stored; it is derived when needed. SetPassword
// fails only for a set id that is not 32 lowercase hex characters.
func SetPassword(k Key, setID string) (state.SecretString, error) {
	if !ValidSetID(setID) {
		return "", errors.New("household: a set id is 32 lowercase hex characters")
	}
	info, err := hex.DecodeString(setID)
	if err != nil { // cannot happen after ValidSetID
		return "", errors.New("household: invalid set id")
	}
	okm, err := hkdf.Key(sha256.New, k[:], []byte(setPasswordSalt), string(info), 32)
	if err != nil {
		return "", fmt.Errorf("household: derive the set password: %w", err)
	}
	return state.SecretString(base64.RawURLEncoding.EncodeToString(okm)), nil
}
