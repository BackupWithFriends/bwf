package pairing

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Known-answer tests against contracts §16. Each derivation is checked twice:
// against the published hex, and against an independent hkdf.Key call made
// here in the test, so that a typo in an info string in the package cannot
// be hidden by a matching typo in the vector.

// counting returns n bytes counting up from start.
func counting(start byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = start + byte(i)
	}
	return b
}

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex in test vector: %v", err)
	}
	return b
}

// refHKDF is the reference derivation written out in full in the test.
func refHKDF(t *testing.T, ikm []byte, info string, n int) []byte {
	t.Helper()
	out, err := hkdf.Key(sha256.New, ikm, nil, info, n)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func checkBytes(t *testing.T, name string, got []byte, wantHex string, ref []byte) {
	t.Helper()
	if h := hex.EncodeToString(got); h != wantHex {
		t.Errorf("%s = %s, want %s (§16)", name, h, wantHex)
	}
	if !bytes.Equal(got, ref) {
		t.Errorf("%s does not match the reference hkdf.Key call", name)
	}
}

// Vectors from contracts §16.
const (
	vecMailboxID   = "2d2f6c3b75a5398ea13d4bb63d3db7c0baa17fa012f834eb4f75f990f9699cbe"
	vecPairingKey  = "ee8978c1dd505f137012de0805381362ee96375fd912f160a92ce6c522c00115"
	vecShareA      = "77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a" // RFC 7748 §6.1, Alice
	vecShareB      = "5dab087e624a8a4b79e17f8b83800ee66f3bb1292618b6fd1c2f8b27ff88e0eb" // RFC 7748 §6.1, Bob
	vecKeyShareA   = "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a"
	vecKeyShareB   = "de9edb7d7b7dc1b4d35b61c2ece435373f8343c85b78674dadfc7e146f882b4f"
	vecDH          = "4a5d9d5ba4ce2de1728e3bf480350f25e07e21c947d19e3376f09b3c1e161742"
	vecPairSecret  = "cf7c438c4da5bff0dad39f649dc0c5008592ae7f58e16319280b6c0454874bc5"
	vecPairID      = "d316dca045ecc880d756db71db9282e5dacd5f164c027d15cb1c671f69507204"
	vecEndpointAB  = "748f5d82681d3efcd6a67c01909d75f84bc75ad4903a9ae212dfd0fae1289fb2"
	vecEndpointBA  = "6cd2bba64a1519f91186a4eebeb6c2309ad777885930ce6b5391818dc3e7d416"
	vecWGPSK       = "b514ac4df9dd4348f5bae0de4f80b20e0099a21758a9d64eb5759cfdbe8a6889"
	vecVerifyBytes = "e896eee43df4"
	vecPhrase      = "tiger noodle tractor tennis cotton violin"
	vecInvite      = "bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com"
	vecMessageAD   = "6277662d70616972696e672d6d73670001612d2f6c3b75a5398ea13d4bb63d3db7c0baa17fa012f834eb4f75f990f9699cbe"
	vecMessageBody = "01606162636465666768696a6b6c6d6e6f707172737475767785003d394c51ea76fc8e9665dcf8d2a19289e446b9163ce0abd248a6c44319"
	vecBlobAD      = "6277662d656e64706f696e742d626c6f62000161d316dca045ecc880d756db71db9282e5dacd5f164c027d15cb1c671f69507204"
	vecBlobBody    = "01909192939495969798999a9b9c9d9e9fa0a1a2a3a4a5a6a714f6c1fc720d15a0962ea1272c994ac90ac53e10cecc712058393fd8856573133b2284676ef9af41961f50f8afdbc0fa53d3154a0643725dfba6b06d168c21bbb089a5f6f94df5a91fbcd04d11b0b63e591bb016b543aca6ad504df82afa5ad36df1bb7cbf8206933ecc5710d9e578ec0571c467d34071c5d2a1a0947c9a23d188"
	vecBlobPlain   = `{"candidates":[{"addr":"198.51.100.7:41820","source":"observed"}],"timestamp":1764790000,"counter":1764790000123}`
)

func vecInviteSecret() InviteSecret {
	var s InviteSecret
	copy(s[:], counting(0x00, 16))
	return s
}

// vecShares returns the two secret shares of §16, which are the X25519
// private keys of RFC 7748 §6.1, so that the DH step can be checked against
// that RFC independently of this package.
func vecShares(t testing.TB) (SecretShare, SecretShare) {
	var a, b SecretShare
	copy(a[:], mustHex(t, vecShareA))
	copy(b[:], mustHex(t, vecShareB))
	return a, b
}

// vecPairKeys derives the §16 pair keys through the package.
func vecPairKeys(t testing.TB) PairKeys {
	a, b := vecShares(t)
	ps, err := DerivePairSecret(a, SlotA, b.KeyShare())
	if err != nil {
		t.Fatal(err)
	}
	return DerivePairKeys(ps)
}

func TestKnownAnswerInviteKeys(t *testing.T) {
	s := vecInviteSecret()
	mailbox, key := DeriveInviteKeys(s)
	checkBytes(t, "mailbox_id", mailbox[:], vecMailboxID, refHKDF(t, s[:], "bwf-mailbox-id-v1", 32))
	checkBytes(t, "pairing_key", key[:], vecPairingKey, refHKDF(t, s[:], "bwf-pairing-key-v1", 32))
	if got := mailbox.Hex(); got != vecMailboxID {
		t.Errorf("MailboxID.Hex = %s", got)
	}

	inv := Invite{Secret: s, Host: "backupwithfriends.com", Port: DefaultRendezvousPort}
	if got := inv.SecretString(); got != vecInvite {
		t.Errorf("invite string = %q, want %q", got, vecInvite)
	}
}

func TestKnownAnswerPairKeys(t *testing.T) {
	a, b := vecShares(t)
	ka, kb := a.KeyShare(), b.KeyShare()
	if h := hex.EncodeToString(ka[:]); h != vecKeyShareA {
		t.Errorf("key_share_a = %s, want %s (RFC 7748 §6.1)", h, vecKeyShareA)
	}
	if h := hex.EncodeToString(kb[:]); h != vecKeyShareB {
		t.Errorf("key_share_b = %s, want %s (RFC 7748 §6.1)", h, vecKeyShareB)
	}

	// Both sides get the same secret, each from its own share and the
	// other's key share.
	ps, err := DerivePairSecret(a, SlotA, kb)
	if err != nil {
		t.Fatal(err)
	}
	psB, err := DerivePairSecret(b, SlotB, ka)
	if err != nil {
		t.Fatal(err)
	}
	if psB != ps {
		t.Fatal("the two sides derived different pair secrets")
	}
	ikm := append(append(mustHex(t, vecDH), ka[:]...), kb[:]...)
	checkBytes(t, "pair_secret", ps[:], vecPairSecret, refHKDF(t, ikm, "bwf-pair-v1", 32))

	k := DerivePairKeys(ps)
	checkBytes(t, "pair_id", k.PairID[:], vecPairID, refHKDF(t, ps[:], "bwf-pair-id-v1", 32))
	checkBytes(t, "endpoint_key_a_to_b", k.EndpointKeyAToB[:], vecEndpointAB, refHKDF(t, ps[:], "bwf-endpoint-key-a-to-b-v1", 32))
	checkBytes(t, "endpoint_key_b_to_a", k.EndpointKeyBToA[:], vecEndpointBA, refHKDF(t, ps[:], "bwf-endpoint-key-b-to-a-v1", 32))
	checkBytes(t, "wg_psk", k.WireGuardPSK[:], vecWGPSK, refHKDF(t, ps[:], "bwf-wg-psk-v1", 32))

	if k.SealKey(SlotA) != k.EndpointKeyAToB || k.SealKey(SlotB) != k.EndpointKeyBToA {
		t.Error("SealKey picks the wrong direction")
	}
	// Slot order matters: a box that claims the wrong slot gets a
	// different secret.
	if wrong, err := DerivePairSecret(a, SlotB, kb); err != nil || wrong == ps {
		t.Errorf("DerivePairSecret ignores the slot (err %v)", err)
	}
}

// TestPairSecretNeedsPrivateKey: the two key shares alone (all that the
// pairing messages carry) do not give the pair secret. This is the property
// that keeps a passive holder of the invite string out (contracts §2.1).
func TestPairSecretNeedsPrivateKey(t *testing.T) {
	a, b := vecShares(t)
	ka, kb := a.KeyShare(), b.KeyShare()
	ps, _ := DerivePairSecret(a, SlotA, kb)
	// An observer could try the public values in place of the private ones.
	var guess SecretShare
	copy(guess[:], ka[:])
	if g, err := DerivePairSecret(guess, SlotA, kb); err == nil && g == ps {
		t.Fatal("the pair secret can be computed from the public key shares")
	}
	// And a fresh observer share gives something else again.
	m, _ := NewSecretShare()
	if g, _ := DerivePairSecret(m, SlotA, kb); g == ps {
		t.Fatal("an unrelated share gives the same pair secret")
	}
}

// TestPairSecretRejectsLowOrder: a key share that is a low-order point
// makes X25519 return all zeros; it must be refused, not used.
func TestPairSecretRejectsLowOrder(t *testing.T) {
	a, _ := vecShares(t)
	for name, h := range map[string]string{
		"zero": "0000000000000000000000000000000000000000000000000000000000000000",
		"one":  "0100000000000000000000000000000000000000000000000000000000000000",
		// A point of order 8 (from the libsodium blocklist).
		"order 8": "e0eb7a7c3b41b8ae1656e3faf19fc46ada098deb9c32b1fd866205165f49b800",
	} {
		var k KeyShare
		copy(k[:], mustHex(t, h))
		if _, err := DerivePairSecret(a, SlotA, k); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: err = %v, want ErrInvalidMessage", name, err)
		}
	}
}

func TestKnownAnswerVerification(t *testing.T) {
	var pk1, pk2 tunnel.PublicKey
	copy(pk1[:], counting(0xa0, 32))
	copy(pk2[:], counting(0x80, 32))

	v, err := verificationBytes(pk1, pk2)
	if err != nil {
		t.Fatal(err)
	}
	ref := refHKDF(t, append(pk2[:], pk1[:]...), "bwf-verify-v1", 6) // lo = pk2
	checkBytes(t, "verify bytes", v[:], vecVerifyBytes, ref)

	p, err := VerificationPhrase(pk1, pk2)
	if err != nil {
		t.Fatal(err)
	}
	if p != vecPhrase {
		t.Errorf("phrase = %q, want %q", p, vecPhrase)
	}
}

func TestKnownAnswerMessageEnvelope(t *testing.T) {
	mailbox, key := DeriveInviteKeys(vecInviteSecret())
	ad := messageAD(mailbox, SlotA)
	if len(ad) != 50 {
		t.Errorf("message AD is %d bytes, want 50", len(ad))
	}
	if h := hex.EncodeToString(ad); h != vecMessageAD {
		t.Errorf("message AD = %s", h)
	}
	var nonce [24]byte
	copy(nonce[:], counting(0x60, 24))
	pt := []byte(`{"kind":"pair"}`)
	body := sealWithNonce(key, nonce, ad, pt)
	if h := hex.EncodeToString(body); h != vecMessageBody {
		t.Errorf("message body = %s", h)
	}
	got, err := openEnvelope(key, ad, mustHex(t, vecMessageBody))
	if err != nil || !bytes.Equal(got, pt) {
		t.Errorf("openEnvelope = %q, %v", got, err)
	}
}

func TestKnownAnswerBlobEnvelope(t *testing.T) {
	k := vecPairKeys(t)
	ad := blobAD(k.PairID, SlotA)
	if len(ad) != 52 {
		t.Errorf("blob AD is %d bytes, want 52", len(ad))
	}
	if h := hex.EncodeToString(ad); h != vecBlobAD {
		t.Errorf("blob AD = %s", h)
	}

	// The package's own encoder must produce exactly the vector plaintext,
	// which pins the JSON field order.
	blob := EndpointBlob{
		Candidates: []Candidate{{Addr: "198.51.100.7:41820", Source: SourceObserved}},
		Timestamp:  time.Unix(1764790000, 0),
		Counter:    1764790000123,
	}
	pt, err := marshalBlob(blob)
	if err != nil {
		t.Fatal(err)
	}
	if string(pt) != vecBlobPlain {
		t.Errorf("blob plaintext = %s\nwant            %s", pt, vecBlobPlain)
	}

	var nonce [24]byte
	copy(nonce[:], counting(0x90, 24))
	body := sealWithNonce(k.EndpointKeyAToB, nonce, ad, pt)
	if h := hex.EncodeToString(body); h != vecBlobBody {
		t.Errorf("blob body = %s", h)
	}
	got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, mustHex(t, vecBlobBody))
	if err != nil {
		t.Fatal(err)
	}
	if got.Counter != blob.Counter || !got.Timestamp.Equal(blob.Timestamp) || got.Timestamp.Location() != time.UTC ||
		len(got.Candidates) != 1 || got.Candidates[0] != blob.Candidates[0] {
		t.Errorf("opened blob = %+v", got)
	}
}
