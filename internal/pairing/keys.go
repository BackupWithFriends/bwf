package pairing

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Constants from contracts §1. Other packages copy these values and name
// this package as the source.
const (
	// InvitePrefix starts every invite string.
	InvitePrefix = "bwf1:"
	// InviteTTL is how long an invite (and its mailbox) lives.
	InviteTTL = 24 * time.Hour
	// DefaultRendezvousPort is used when an invite names no port.
	DefaultRendezvousPort = 443
	// DefaultRendezvousHost is the public rendezvous.
	DefaultRendezvousHost = "rv.backupwithfriends.com"
	// MaxMessageSize is the largest sealed pairing message.
	MaxMessageSize = 4096
	// MaxBlobSize is the largest sealed endpoint blob.
	MaxBlobSize = 1024
	// MaxCandidates is the most candidates an endpoint blob may carry.
	MaxCandidates = 8
	// VerificationWords is the number of words in a verification phrase.
	VerificationWords = 6
)

// ProtoVersions lists the pair protocol versions this box supports
// (contracts §4.3). Treat it as read-only.
var ProtoVersions = []int{1}

// HKDF info strings (contracts §2.1). Each output is its own HKDF call.
const (
	infoMailboxID     = "bwf-mailbox-id-v1"
	infoPairingKey    = "bwf-pairing-key-v1"
	infoPairSecret    = "bwf-pair-v1"
	infoPairID        = "bwf-pair-id-v1"
	infoEndpointKeyAB = "bwf-endpoint-key-a-to-b-v1"
	infoEndpointKeyBA = "bwf-endpoint-key-b-to-a-v1"
	infoWireGuardPSK  = "bwf-wg-psk-v1"
	infoVerify        = "bwf-verify-v1"
)

// derive runs HKDF-SHA256 with an empty salt and copies length bytes of
// output into dst. The only possible error from hkdf.Key is for an over-long
// output, which cannot happen with the fixed lengths used here.
func derive(dst []byte, ikm []byte, info string) {
	out, err := hkdf.Key(sha256.New, ikm, nil, info, len(dst))
	if err != nil {
		panic("pairing: HKDF failed: " + err.Error())
	}
	copy(dst, out)
}

// DeriveInviteKeys derives the mailbox ID and the pairing-message key from
// an invite secret (contracts §2.1).
func DeriveInviteKeys(s InviteSecret) (MailboxID, PairingKey) {
	var id MailboxID
	var key PairingKey
	derive(id[:], s[:], infoMailboxID)
	derive(key[:], s[:], infoPairingKey)
	return id, key
}

// DerivePairSecret computes the pair secret from this box's secret share
// and the partner's key share (contracts §2.1):
//
//	dh          = X25519(own secret share, partner key share)
//	pair_secret = HKDF(dh || key_share_a || key_share_b, "bwf-pair-v1")
//
// ownSlot says which slot this box writes, so that the two key shares go
// into the HKDF input in slot order (slot a's first) on both sides.
//
// Only the two boxes know an X25519 private key, so someone who reads both
// pairing messages (anyone with the invite string) learns the two key
// shares but not dh, and so not the pair secret. Mixing the key shares in
// binds the secret to this exchange.
//
// The error is ErrInvalidMessage when the partner's key share is a
// low-order point (X25519 gives an all-zero result); a box only ever sends
// valid key shares, so this means a hostile or broken partner.
func DerivePairSecret(own SecretShare, ownSlot Slot, partner KeyShare) (PairSecret, error) {
	if !ownSlot.Valid() {
		return PairSecret{}, errors.New("pairing: DerivePairSecret: invalid slot")
	}
	priv, err := ecdh.X25519().NewPrivateKey(own[:])
	if err != nil {
		return PairSecret{}, errors.New("pairing: invalid secret share")
	}
	pub, err := ecdh.X25519().NewPublicKey(partner[:])
	if err != nil {
		return PairSecret{}, invalidField(whatMessage, "key_share")
	}
	dh, err := priv.ECDH(pub)
	if err != nil {
		// crypto/ecdh rejects an all-zero shared secret (a low-order
		// point). Do not wrap err; name the field only.
		return PairSecret{}, invalidField(whatMessage, "key_share")
	}
	shareA, shareB := own.KeyShare(), partner
	if ownSlot == SlotB {
		shareA, shareB = partner, own.KeyShare()
	}
	ikm := make([]byte, 0, 96)
	ikm = append(ikm, dh...)
	ikm = append(ikm, shareA[:]...)
	ikm = append(ikm, shareB[:]...)
	var ps PairSecret
	derive(ps[:], ikm, infoPairSecret)
	return ps, nil
}

// PairKeys holds everything derived from a pair secret.
type PairKeys struct {
	PairID          PairID
	EndpointKeyAToB EndpointKey // slot a seals, slot b opens
	EndpointKeyBToA EndpointKey // slot b seals, slot a opens
	WireGuardPSK    tunnel.PresharedKey
}

const redactedPairKeys = "(pair keys)"

// String returns a fixed placeholder.
func (k PairKeys) String() string { return redactedPairKeys }

// Format implements fmt.Formatter so that every verb prints the placeholder.
func (k PairKeys) Format(f fmt.State, verb rune) { io.WriteString(f, redactedPairKeys) }

// LogValue implements slog.LogValuer with the placeholder.
func (k PairKeys) LogValue() slog.Value { return slog.StringValue(redactedPairKeys) }

// MarshalText implements encoding.TextMarshaler with the placeholder.
func (k PairKeys) MarshalText() ([]byte, error) { return []byte(redactedPairKeys), nil }

// DerivePairKeys derives the pair ID, both endpoint-blob keys and the
// WireGuard preshared key from a pair secret (contracts §2.1).
func DerivePairKeys(ps PairSecret) PairKeys {
	var k PairKeys
	derive(k.PairID[:], ps[:], infoPairID)
	derive(k.EndpointKeyAToB[:], ps[:], infoEndpointKeyAB)
	derive(k.EndpointKeyBToA[:], ps[:], infoEndpointKeyBA)
	derive(k.WireGuardPSK[:], ps[:], infoWireGuardPSK)
	return k
}

// SealKey returns the key that the given writer slot seals its endpoint
// blobs with: slot a uses EndpointKeyAToB and slot b uses EndpointKeyBToA.
// To open the partner's blob, use SealKey(mySlot.Other()). It panics on an
// invalid slot.
func (k PairKeys) SealKey(writer Slot) EndpointKey {
	switch writer {
	case SlotA:
		return k.EndpointKeyAToB
	case SlotB:
		return k.EndpointKeyBToA
	}
	panic("pairing: SealKey called with an invalid slot")
}

// ---------------------------------------------------------------------------
// Verification phrase (contracts §2.2, §2.3)

// wordlistFile is the 256-word list; line i is the word for byte value i.
// It is part of the protocol, and a test pins its SHA-256.
//
//go:embed wordlist.txt
var wordlistFile string

// words is wordlistFile split into lines, checked once at start-up.
var words = loadWords(wordlistFile)

// loadWords splits the embedded list. The tests check every rule from
// contracts §2.3; here we only make sure indexing by a byte is safe.
func loadWords(file string) []string {
	w := strings.Split(strings.TrimSuffix(file, "\n"), "\n")
	if len(w) != 256 {
		panic(fmt.Sprintf("pairing: embedded word list has %d words, want 256", len(w)))
	}
	return w
}

// WordList returns a copy of the 256 words; word i encodes byte value i.
// The household recovery sheet uses the same list (contracts §19.2.3).
func WordList() []string {
	return append([]string(nil), words...)
}

// verificationBytes returns the HKDF output that selects the phrase words.
func verificationBytes(pk1, pk2 tunnel.PublicKey) ([VerificationWords]byte, error) {
	var v [VerificationWords]byte
	if pk1 == pk2 {
		return v, errors.New("pairing: cannot pair a server with itself (both public keys are the same)")
	}
	lo, hi := pk1, pk2
	if bytes.Compare(lo[:], hi[:]) > 0 {
		lo, hi = hi, lo
	}
	ikm := make([]byte, 0, 64)
	ikm = append(ikm, lo[:]...)
	ikm = append(ikm, hi[:]...)
	derive(v[:], ikm, infoVerify)
	return v, nil
}

// VerificationPhrase returns the six-word phrase both users compare after
// pairing (plan §6.2 step 4). The order of the arguments does not matter.
func VerificationPhrase(pk1, pk2 tunnel.PublicKey) (string, error) {
	v, err := verificationBytes(pk1, pk2)
	if err != nil {
		return "", err
	}
	out := make([]string, len(v))
	for i, b := range v {
		out[i] = words[b]
	}
	return strings.Join(out, " "), nil
}
