package pairing

import (
	"crypto/rand"
	"errors"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
)

// Envelope layout shared by pairing messages (contracts §4.1) and endpoint
// blobs (§5.2):
//
//	body = format (1 byte, 0x01) || nonce (24 bytes) || XChaCha20-Poly1305 ciphertext with tag
const (
	formatV1      = 0x01
	nonceSize     = chacha20poly1305.NonceSizeX // 24
	tagSize       = chacha20poly1305.Overhead   // 16
	envelopeExtra = 1 + nonceSize + tagSize     // 41: the smallest valid body
	idSize        = 32
)

// Labels at the start of the associated data. They keep a pairing message
// from ever being accepted as an endpoint blob, and the other way round.
const (
	labelMessage = "bwf-pairing-msg"   // 15 bytes
	labelBlob    = "bwf-endpoint-blob" // 17 bytes
)

// Errors returned when opening or sealing. Errors that carry more detail
// wrap one of these, so test them with errors.Is.
var (
	// ErrMalformed means the body is too short to be an envelope.
	ErrMalformed = errors.New("the sealed data from the meeting point is malformed (too short)")
	// ErrUnsupportedFormat means the format byte is not 0x01. The returned
	// error names the format number and wraps this value.
	ErrUnsupportedFormat = errors.New("unsupported format")
	// ErrDecrypt means authentication failed: wrong key, wrong slot, wrong
	// mailbox or pair ID, or altered data.
	ErrDecrypt = errors.New("could not decrypt the friend's pairing message (the invite is wrong, or the message was altered)")
	// ErrInvalidMessage means the plaintext decrypted but breaks the rules.
	// The returned error names the field but never echoes its value.
	ErrInvalidMessage = errors.New("invalid content")
	// ErrTooLarge means the sealed size would exceed (or exceeds) the limit.
	ErrTooLarge = errors.New("the sealed data is larger than the protocol allows")
)

// wrappedError is an error with its own message that still matches a
// sentinel through errors.Is.
type wrappedError struct {
	msg      string
	sentinel error
}

func (e *wrappedError) Error() string { return e.msg }
func (e *wrappedError) Unwrap() error { return e.sentinel }

// formatError is what openEnvelope returns for an unknown format byte. The
// public Open functions turn it into a message naming what was opened.
type formatError struct{ got byte }

func (e *formatError) Error() string {
	return fmt.Sprintf("format %d is not supported by this version of bwf (supports 1)", e.got)
}
func (e *formatError) Unwrap() error { return ErrUnsupportedFormat }

// buildAD returns label || 0x00 || format || slot || id: the fixed binary
// associated data of contracts §4.1 and §5.2.
func buildAD(label string, slot Slot, id [idSize]byte) []byte {
	ad := make([]byte, 0, len(label)+3+idSize)
	ad = append(ad, label...)
	ad = append(ad, 0x00, formatV1, byte(slot))
	ad = append(ad, id[:]...)
	return ad
}

// messageAD is the 50-byte associated data of a pairing message written to
// the given slot of the given mailbox (contracts §4.1).
func messageAD(mailbox MailboxID, slot Slot) []byte {
	return buildAD(labelMessage, slot, mailbox)
}

// blobAD is the 52-byte associated data of an endpoint blob written by the
// given slot for the given pair ID (contracts §5.2).
func blobAD(pairID PairID, writer Slot) []byte {
	return buildAD(labelBlob, writer, pairID)
}

// sealWithNonce returns 0x01 || nonce || XChaCha20-Poly1305.Seal(plaintext, ad).
// Only tests call it with a fixed nonce; sealRandom draws a fresh one.
func sealWithNonce(key [32]byte, nonce [24]byte, ad, plaintext []byte) []byte {
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		// NewX fails only for a key of the wrong length, which the array
		// type rules out.
		panic("pairing: chacha20poly1305.NewX failed: " + err.Error())
	}
	body := make([]byte, 0, envelopeExtra+len(plaintext))
	body = append(body, formatV1)
	body = append(body, nonce[:]...)
	return aead.Seal(body, nonce[:], plaintext, ad)
}

// sealRandom checks the sealed size against limit, draws a random nonce from
// crypto/rand and seals.
func sealRandom(key [32]byte, ad, plaintext []byte, limit int) ([]byte, error) {
	if envelopeExtra+len(plaintext) > limit {
		return nil, ErrTooLarge
	}
	var nonce [nonceSize]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("pairing: read random nonce: %w", err)
	}
	return sealWithNonce(key, nonce, ad, plaintext), nil
}

// openEnvelope checks the length and format byte and returns the plaintext.
// Errors: ErrMalformed, a *formatError wrapping ErrUnsupportedFormat, or
// ErrDecrypt.
func openEnvelope(key [32]byte, ad, body []byte) ([]byte, error) {
	if len(body) < envelopeExtra {
		return nil, ErrMalformed
	}
	if body[0] != formatV1 {
		return nil, &formatError{got: body[0]}
	}
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		panic("pairing: chacha20poly1305.NewX failed: " + err.Error())
	}
	nonce := body[1 : 1+nonceSize]
	pt, err := aead.Open(nil, nonce, body[1+nonceSize:], ad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

// openSized applies the size limit, opens the envelope and words the errors
// for what is being opened ("pairing message" or "endpoint blob").
func openSized(key [32]byte, ad, body []byte, limit int, what string) ([]byte, error) {
	if len(body) > limit {
		return nil, ErrTooLarge
	}
	pt, err := openEnvelope(key, ad, body)
	if err == nil {
		return pt, nil
	}
	var fe *formatError
	switch {
	case errors.As(err, &fe):
		return nil, &wrappedError{msg: what + " " + fe.Error(), sentinel: ErrUnsupportedFormat}
	case errors.Is(err, ErrDecrypt) && what != whatMessage:
		return nil, &wrappedError{
			msg:      "could not decrypt the friend's " + what + " (the keys are wrong, or the " + what + " was altered)",
			sentinel: ErrDecrypt,
		}
	}
	return nil, err
}

const (
	whatMessage = "pairing message"
	whatBlob    = "endpoint blob"
)

// invalidField returns an error wrapping ErrInvalidMessage that names a
// field but never its value.
func invalidField(what, field string) error {
	return &wrappedError{msg: "invalid " + what + ": invalid " + field, sentinel: ErrInvalidMessage}
}
