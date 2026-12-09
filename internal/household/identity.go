package household

// The recovery identity (contracts §22.4): an Ed25519 key pair derived
// from the household key and one friend's WireGuard public key. The
// owner's box registers the public half with that friend (write-once);
// a replacement box that holds the same household key (imported from the
// recovery sheet) derives the same key pair and proves the sheet with a
// signature over the replace exchange (pairing.ReplaceTranscript).
//
// One identity per friend: the friend's key is HKDF's info, so two friends
// hold different public keys and cannot tell that they store for the same
// household. The seed and the private key are never stored, logged or
// sent: they are derived when needed and dropped.

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// identitySalt is the HKDF salt of the recovery identity (contracts
// §22.4.1): 24 ASCII bytes.
const identitySalt = "bwf/v1/recovery-identity"

// redactedIdentity is what an IdentityKey prints as.
const redactedIdentity = "(recovery identity)"

// IdentityKey is the private half of a recovery identity. It follows the
// contracts §0.3 pattern: String, Format, LogValue and MarshalText give
// "(recovery identity)"; the key itself only signs (Sign).
type IdentityKey struct {
	priv ed25519.PrivateKey
}

// Sign returns the Ed25519 signature of msg (64 bytes).
func (k IdentityKey) Sign(msg []byte) []byte { return ed25519.Sign(k.priv, msg) }

// IsZero reports whether k holds no key.
func (k IdentityKey) IsZero() bool { return len(k.priv) == 0 }

// String, Format, LogValue and MarshalText never show the key.
func (k IdentityKey) String() string                      { return redactedIdentity }
func (k IdentityKey) Format(f fmt.State, verb rune)       { io.WriteString(f, redactedIdentity) }
func (k IdentityKey) LogValue() slog.Value                { return slog.StringValue(redactedIdentity) }
func (k IdentityKey) MarshalText() ([]byte, error)        { return []byte(redactedIdentity), nil }
func (k IdentityKey) GoString() string                    { return redactedIdentity }
func (k IdentityKey) MarshalJSON() ([]byte, error)        { return []byte(`"` + redactedIdentity + `"`), nil }
func (k IdentityKey) AppendText(b []byte) ([]byte, error) { return append(b, redactedIdentity...), nil }

// identitySeed is the 32-byte Ed25519 seed of the identity for friend
// (contracts §22.4.1):
//
//	seed = HKDF-SHA256(ikm = household key, salt = "bwf/v1/recovery-identity",
//	                   info = the friend's WireGuard public key (32 raw bytes),
//	                   length = 32)
func identitySeed(k Key, friend tunnel.PublicKey) ([]byte, error) {
	return hkdf.Key(sha256.New, k[:], []byte(identitySalt), string(friend[:]), ed25519.SeedSize)
}

// RecoveryIdentity derives the recovery identity of household key k for
// the friend whose WireGuard public key is friend: the public key (sent to
// that friend only) and the private key (to sign a replace proof, then
// dropped). It fails only if HKDF fails, which it cannot for these sizes.
func RecoveryIdentity(k Key, friend tunnel.PublicKey) (ed25519.PublicKey, IdentityKey, error) {
	seed, err := identitySeed(k, friend)
	if err != nil {
		return nil, IdentityKey{}, fmt.Errorf("household: derive the recovery identity: %w", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	return priv.Public().(ed25519.PublicKey), IdentityKey{priv: priv}, nil
}

// VerifyProof checks an Ed25519 signature (a replace proof, contracts
// §22.4.3) made with the identity whose public key is pub. A key that is
// not 32 bytes or a signature that is not 64 bytes never verifies.
func VerifyProof(pub []byte, msg, sig []byte) bool {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), msg, sig)
}
