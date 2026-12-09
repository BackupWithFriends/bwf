package household

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// seq returns n bytes counting up from start.
func seq(start byte) (out [32]byte) {
	for i := range out {
		out[i] = start + byte(i)
	}
	return out
}

// TestRecoveryIdentityVectors checks contracts §22.16. If this fails, the
// implementation disagrees with the contract: stop and report, never
// change the vectors.
func TestRecoveryIdentityVectors(t *testing.T) {
	k := Key(seq(0x00))
	friend := tunnel.PublicKey(seq(0x20))

	seed, err := identitySeed(k, friend)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(seed); got != "dc03197db423d6e4706f79e881cda45b7bb98a36cffd57ed8e3f158541e10982" {
		t.Errorf("seed = %s", got)
	}
	pub, priv, err := RecoveryIdentity(k, friend)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(pub); got != "7d17d47cf3e19b00b63e128d74a5723046b7506b28bffe5c095e1903e9c1a2a7" {
		t.Errorf("public = %s", got)
	}
	if got := base64.StdEncoding.EncodeToString(pub); got != "fRfUfPPhmwC2PhKNdKVyMEa3UGsov/5cCV4ZA+nBoqc=" {
		t.Errorf("public base64 = %s", got)
	}

	tr := pairing.ReplaceTranscript(pairing.MailboxID(seq(0x40)), friend, pairing.KeyShare(seq(0x60)),
		tunnel.PublicKey(seq(0x80)), pairing.KeyShare(seq(0xa0)))
	if len(tr) != 181 || pairing.ReplaceTranscriptSize != 181 {
		t.Fatalf("transcript is %d bytes", len(tr))
	}
	if sum := sha256.Sum256(tr); hex.EncodeToString(sum[:]) != "6ae1992b0ad1cdf3d17266173ef9922084efc3782a0f6b7b06781c2b82b8d7f9" {
		t.Errorf("transcript sha256 = %x", sum)
	}
	sig := priv.Sign(tr)
	want := "e79daa40a55228d3f2c04e30495c34cdf9cb083ac87bb24556a3cd423791ccf6" +
		"dcdf699d5e14230ef3910b39664542e42ddea22ca20b2ca2398172266f259e0a"
	if got := hex.EncodeToString(sig); got != want {
		t.Errorf("proof = %s", got)
	}
	if !VerifyProof(pub, tr, sig) {
		t.Error("the proof does not verify")
	}

	other, _, err := RecoveryIdentity(k, tunnel.PublicKey(seq(0x21)))
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(other); got != "cb9f2da397a6828217ecd6dff5cfce45cf3e9fd0c707d64572cc78a182957f95" {
		t.Errorf("public for friend 0x21.. = %s", got)
	}
}

// TestReplaceProofBinding: a proof verifies only for the exact transcript
// (each field changed fails), only with the identity of that friend, and
// not with another household key.
func TestReplaceProofBinding(t *testing.T) {
	k := Key(seq(0x00))
	friend := tunnel.PublicKey(seq(0x20))
	pub, priv, _ := RecoveryIdentity(k, friend)
	mb, shA, acc, shB := pairing.MailboxID(seq(0x40)), pairing.KeyShare(seq(0x60)), tunnel.PublicKey(seq(0x80)), pairing.KeyShare(seq(0xa0))
	tr := pairing.ReplaceTranscript(mb, friend, shA, acc, shB)
	sig := priv.Sign(tr)

	flip := func(b [32]byte) [32]byte { b[7] ^= 1; return b }
	variants := map[string][]byte{
		"mailbox (replayed into another invite)": pairing.ReplaceTranscript(pairing.MailboxID(flip(mb)), friend, shA, acc, shB),
		"inviter key (another friend)":           pairing.ReplaceTranscript(mb, tunnel.PublicKey(flip(friend)), shA, acc, shB),
		"key share a (man in the middle)":        pairing.ReplaceTranscript(mb, friend, pairing.KeyShare(flip(shA)), acc, shB),
		"acceptor key (another server)":          pairing.ReplaceTranscript(mb, friend, shA, tunnel.PublicKey(flip(acc)), shB),
		"key share b (man in the middle)":        pairing.ReplaceTranscript(mb, friend, shA, acc, pairing.KeyShare(flip(shB))),
	}
	for name, v := range variants {
		if VerifyProof(pub, v, sig) {
			t.Errorf("a proof verified with a changed %s", name)
		}
	}
	// Another friend holds another identity.
	pub2, _, _ := RecoveryIdentity(k, tunnel.PublicKey(flip(friend)))
	if bytes.Equal(pub, pub2) || VerifyProof(pub2, tr, sig) {
		t.Error("the identity for another friend verifies the proof")
	}
	// Another household key (a box without the sheet) signs in vain.
	_, wrong, _ := RecoveryIdentity(Key(seq(0x01)), friend)
	if VerifyProof(pub, tr, wrong.Sign(tr)) {
		t.Error("a proof from another household key verified")
	}
	if VerifyProof(pub[:31], tr, sig) || VerifyProof(pub, tr, sig[:63]) {
		t.Error("a short key or signature verified")
	}
}

// TestIdentityKeyRedacted: the private key never prints.
func TestIdentityKeyRedacted(t *testing.T) {
	_, priv, _ := RecoveryIdentity(Key(seq(0x00)), tunnel.PublicKey(seq(0x20)))
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "k", priv)
	txt, _ := priv.MarshalText()
	for _, s := range []string{fmt.Sprint(priv), fmt.Sprintf("%v %+v %#v %s %x %q", priv, priv, priv, priv, priv, priv), buf.String(), string(txt)} {
		if !strings.Contains(s, "(recovery identity)") || strings.Contains(s, "dc03") {
			t.Errorf("identity key printed as %q", s)
		}
	}
}
