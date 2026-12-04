// Package pairing implements the pure, I/O-free parts of pairing two boxes
// (plan §6, contracts §2 to §5 and §8): invite strings, the HKDF key
// schedule, the sealed pairing message, the sealed endpoint blob with its
// replay counter, pair-protocol version negotiation and the verification
// phrase.
//
// Nothing here opens sockets or files or reads the clock; the caller passes
// time in. Randomness comes from crypto/rand.
//
// Every secret type in this package prints a fixed placeholder for every
// fmt verb, slog and encoding/json (MarshalText). The real value comes only
// from an explicitly named method (Base64Secret, Hex or SecretString), the
// same pattern as tunnel.PrivateKey.
package pairing

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// ---------------------------------------------------------------------------
// Slots

// Slot names one of the two mailbox slots (contracts §0.2). The values are
// the ASCII bytes used in rendezvous URLs and in associated data.
type Slot byte

const (
	SlotA Slot = 'a' // the inviter
	SlotB Slot = 'b' // the acceptor
)

// Valid reports whether s is SlotA or SlotB.
func (s Slot) Valid() bool { return s == SlotA || s == SlotB }

// Other returns the other slot. It panics on an invalid slot, which is a
// programming error.
func (s Slot) Other() Slot {
	switch s {
	case SlotA:
		return SlotB
	case SlotB:
		return SlotA
	}
	panic("pairing: Other called on an invalid slot")
}

// String returns "a" or "b", or "invalid slot" for anything else.
func (s Slot) String() string {
	if !s.Valid() {
		return "invalid slot"
	}
	return string(rune(s))
}

// ParseSlot parses "a" or "b".
func ParseSlot(s string) (Slot, error) {
	switch s {
	case "a":
		return SlotA, nil
	case "b":
		return SlotB, nil
	}
	return 0, errors.New("pairing: invalid slot (want a or b)")
}

// ---------------------------------------------------------------------------
// Secret types. Each follows contracts §0.3: String, Format, LogValue and
// MarshalText give a placeholder; there is no UnmarshalText; the real value
// is available only from Base64Secret (or Hex for the two IDs).

// InviteSecretSize is the length of an invite's root secret (contracts §1).
const InviteSecretSize = 16

// InviteSecret is the 16-byte root secret of an invite. Everything else the
// invite protects (mailbox ID and pairing key) is derived from it.
type InviteSecret [InviteSecretSize]byte

// PairingKey is the XChaCha20-Poly1305 key for the two pairing messages.
type PairingKey [32]byte

// SecretShare is one side's ephemeral X25519 private key for one pairing
// exchange (contracts §2.1). Each box makes a fresh one per invite or
// accept and sends only its public half, the KeyShare. The pair secret is
// derived from the X25519 shared secret of the two, so someone who only
// reads the two pairing messages (for example, anyone holding the invite
// string) cannot compute it.
type SecretShare [32]byte

// KeyShare is the public half of a SecretShare: the X25519 public key that
// travels in the pairing message. It is not secret.
type KeyShare [32]byte

// PairSecret is the per-pairing root secret, derived from the X25519
// exchange of the two shares.
type PairSecret [32]byte

// EndpointKey is the XChaCha20-Poly1305 key for one direction of endpoint
// blobs.
type EndpointKey [32]byte

// MailboxID is the rendezvous mailbox name for an invite. It is a bearer
// token: whoever knows it can read and write the mailbox.
type MailboxID [32]byte

// PairID is the rendezvous endpoint-blob name for a pairing. Like MailboxID
// it is a bearer token.
type PairID [32]byte

// Placeholders printed instead of the secret values.
const (
	redactedInviteSecret = "(invite secret)"
	redactedPairingKey   = "(pairing key)"
	redactedSecretShare  = "(secret share)"
	redactedPairSecret   = "(pair secret)"
	redactedEndpointKey  = "(endpoint key)"
	redactedMailboxID    = "(mailbox id)"
	redactedPairID       = "(pair id)"
)

// NewInviteSecret returns a fresh random invite secret.
func NewInviteSecret() (InviteSecret, error) {
	var s InviteSecret
	if _, err := rand.Read(s[:]); err != nil {
		return InviteSecret{}, fmt.Errorf("pairing: read random invite secret: %w", err)
	}
	return s, nil
}

// NewSecretShare returns a fresh random secret share. Any 32 bytes are a
// valid X25519 private key (RFC 7748 clamps them when they are used).
func NewSecretShare() (SecretShare, error) {
	var s SecretShare
	if _, err := rand.Read(s[:]); err != nil {
		return SecretShare{}, fmt.Errorf("pairing: read random secret share: %w", err)
	}
	return s, nil
}

// ParseSecretShare parses the standard base64 form written by
// SecretShare.Base64Secret. The input is never included in the error.
func ParseSecretShare(b64 string) (SecretShare, error) {
	var s SecretShare
	b, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil || len(b) != len(s) {
		return SecretShare{}, errors.New("pairing: invalid secret share (want base64 of 32 bytes)")
	}
	copy(s[:], b)
	return s, nil
}

// --- InviteSecret

// IsZero reports whether s is all zeros (that is, unset).
func (s InviteSecret) IsZero() bool { return s == InviteSecret{} }

// String returns a fixed placeholder, never the secret.
func (s InviteSecret) String() string { return redactedInviteSecret }

// Format implements fmt.Formatter so that every verb prints the placeholder
// (see tunnel.PrivateKey.Format for why String alone is not enough).
func (s InviteSecret) Format(f fmt.State, verb rune) { io.WriteString(f, redactedInviteSecret) }

// LogValue implements slog.LogValuer with the placeholder.
func (s InviteSecret) LogValue() slog.Value { return slog.StringValue(redactedInviteSecret) }

// MarshalText implements encoding.TextMarshaler with the placeholder, so
// that encoding/json never writes the secret by accident.
func (s InviteSecret) MarshalText() ([]byte, error) { return []byte(redactedInviteSecret), nil }

// Base64Secret returns the standard base64 encoding of the invite secret.
//
// WARNING: this is a secret. Only call it where the secret must be stored,
// never for logging or display.
func (s InviteSecret) Base64Secret() string { return base64.StdEncoding.EncodeToString(s[:]) }

// --- PairingKey

// IsZero reports whether k is all zeros (that is, unset).
func (k PairingKey) IsZero() bool { return k == PairingKey{} }

// String returns a fixed placeholder, never the key.
func (k PairingKey) String() string { return redactedPairingKey }

// Format implements fmt.Formatter; see InviteSecret.Format.
func (k PairingKey) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPairingKey) }

// LogValue implements slog.LogValuer; see InviteSecret.LogValue.
func (k PairingKey) LogValue() slog.Value { return slog.StringValue(redactedPairingKey) }

// MarshalText implements encoding.TextMarshaler; see InviteSecret.MarshalText.
func (k PairingKey) MarshalText() ([]byte, error) { return []byte(redactedPairingKey), nil }

// Base64Secret returns the standard base64 encoding of the key.
//
// WARNING: this is a secret. Only call it where the secret must be stored,
// never for logging or display.
func (k PairingKey) Base64Secret() string { return base64.StdEncoding.EncodeToString(k[:]) }

// --- SecretShare

// IsZero reports whether s is all zeros (that is, unset).
func (s SecretShare) IsZero() bool { return s == SecretShare{} }

// String returns a fixed placeholder, never the share.
func (s SecretShare) String() string { return redactedSecretShare }

// Format implements fmt.Formatter; see InviteSecret.Format.
func (s SecretShare) Format(f fmt.State, verb rune) { io.WriteString(f, redactedSecretShare) }

// LogValue implements slog.LogValuer; see InviteSecret.LogValue.
func (s SecretShare) LogValue() slog.Value { return slog.StringValue(redactedSecretShare) }

// MarshalText implements encoding.TextMarshaler; see InviteSecret.MarshalText.
func (s SecretShare) MarshalText() ([]byte, error) { return []byte(redactedSecretShare), nil }

// Base64Secret returns the standard base64 encoding of the share.
//
// WARNING: this is a secret. Only call it where the secret must be stored,
// never for logging, display or sending: only KeyShare is ever sent.
func (s SecretShare) Base64Secret() string { return base64.StdEncoding.EncodeToString(s[:]) }

// KeyShare returns the X25519 public key for s, which is what the pairing
// message carries.
func (s SecretShare) KeyShare() KeyShare {
	priv, err := ecdh.X25519().NewPrivateKey(s[:])
	if err != nil {
		// NewPrivateKey fails only for a key that is not 32 bytes long.
		panic("pairing: X25519 private key: " + err.Error())
	}
	var k KeyShare
	copy(k[:], priv.PublicKey().Bytes())
	return k
}

// --- KeyShare (public)

// IsZero reports whether k is all zeros (that is, unset).
func (k KeyShare) IsZero() bool { return k == KeyShare{} }

// String returns the standard base64 encoding. A key share is public.
func (k KeyShare) String() string { return base64.StdEncoding.EncodeToString(k[:]) }

// ParseKeyShare parses the standard base64 form written by KeyShare.String.
func ParseKeyShare(b64 string) (KeyShare, error) {
	var k KeyShare
	b, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil || len(b) != len(k) {
		return KeyShare{}, errors.New("pairing: invalid key share (want base64 of 32 bytes)")
	}
	copy(k[:], b)
	return k, nil
}

// --- PairSecret

// IsZero reports whether s is all zeros (that is, unset).
func (s PairSecret) IsZero() bool { return s == PairSecret{} }

// String returns a fixed placeholder, never the secret.
func (s PairSecret) String() string { return redactedPairSecret }

// Format implements fmt.Formatter; see InviteSecret.Format.
func (s PairSecret) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPairSecret) }

// LogValue implements slog.LogValuer; see InviteSecret.LogValue.
func (s PairSecret) LogValue() slog.Value { return slog.StringValue(redactedPairSecret) }

// MarshalText implements encoding.TextMarshaler; see InviteSecret.MarshalText.
func (s PairSecret) MarshalText() ([]byte, error) { return []byte(redactedPairSecret), nil }

// Base64Secret returns the standard base64 encoding of the pair secret.
//
// WARNING: this is a secret. Only call it where the secret must be stored,
// never for logging or display.
func (s PairSecret) Base64Secret() string { return base64.StdEncoding.EncodeToString(s[:]) }

// --- EndpointKey

// IsZero reports whether k is all zeros (that is, unset).
func (k EndpointKey) IsZero() bool { return k == EndpointKey{} }

// String returns a fixed placeholder, never the key.
func (k EndpointKey) String() string { return redactedEndpointKey }

// Format implements fmt.Formatter; see InviteSecret.Format.
func (k EndpointKey) Format(f fmt.State, verb rune) { io.WriteString(f, redactedEndpointKey) }

// LogValue implements slog.LogValuer; see InviteSecret.LogValue.
func (k EndpointKey) LogValue() slog.Value { return slog.StringValue(redactedEndpointKey) }

// MarshalText implements encoding.TextMarshaler; see InviteSecret.MarshalText.
func (k EndpointKey) MarshalText() ([]byte, error) { return []byte(redactedEndpointKey), nil }

// Base64Secret returns the standard base64 encoding of the key.
//
// WARNING: this is a secret. Only call it where the secret must be stored,
// never for logging or display.
func (k EndpointKey) Base64Secret() string { return base64.StdEncoding.EncodeToString(k[:]) }

// --- MailboxID

// IsZero reports whether id is all zeros (that is, unset).
func (id MailboxID) IsZero() bool { return id == MailboxID{} }

// String returns a fixed placeholder, never the ID.
func (id MailboxID) String() string { return redactedMailboxID }

// Format implements fmt.Formatter; see InviteSecret.Format.
func (id MailboxID) Format(f fmt.State, verb rune) { io.WriteString(f, redactedMailboxID) }

// LogValue implements slog.LogValuer; see InviteSecret.LogValue.
func (id MailboxID) LogValue() slog.Value { return slog.StringValue(redactedMailboxID) }

// MarshalText implements encoding.TextMarshaler; see InviteSecret.MarshalText.
func (id MailboxID) MarshalText() ([]byte, error) { return []byte(redactedMailboxID), nil }

// Hex returns the 64-character lowercase hex form used in rendezvous URLs.
//
// WARNING: this is a bearer token at the rendezvous. Only call it to build
// a request or to store it, never for logging or display.
func (id MailboxID) Hex() string { return hex.EncodeToString(id[:]) }

// --- PairID

// IsZero reports whether id is all zeros (that is, unset).
func (id PairID) IsZero() bool { return id == PairID{} }

// String returns a fixed placeholder, never the ID.
func (id PairID) String() string { return redactedPairID }

// Format implements fmt.Formatter; see InviteSecret.Format.
func (id PairID) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPairID) }

// LogValue implements slog.LogValuer; see InviteSecret.LogValue.
func (id PairID) LogValue() slog.Value { return slog.StringValue(redactedPairID) }

// MarshalText implements encoding.TextMarshaler; see InviteSecret.MarshalText.
func (id PairID) MarshalText() ([]byte, error) { return []byte(redactedPairID), nil }

// Hex returns the 64-character lowercase hex form used in rendezvous URLs.
//
// WARNING: this is a bearer token at the rendezvous. Only call it to build
// a request or to store it, never for logging or display.
func (id PairID) Hex() string { return hex.EncodeToString(id[:]) }
