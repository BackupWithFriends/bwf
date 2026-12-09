package pairing

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"
)

// leaks reports whether out contains any encoding of secret: hex, base64,
// base32 (either case), or the raw bytes.
func leaks(out string, secret []byte) bool {
	encs := []string{
		hex.EncodeToString(secret),
		base64.StdEncoding.EncodeToString(secret),
		inviteEncoding.EncodeToString(secret),
		strings.ToLower(inviteEncoding.EncodeToString(secret)),
		string(secret),
	}
	for _, e := range encs {
		if strings.Contains(out, e) {
			return true
		}
	}
	// %d and %v on a raw array print decimal bytes, like "[17 34 ...]".
	return strings.Contains(out, strings.Trim(fmt.Sprint(secret[:8]), "[]"))
}

// renderAll prints v through every path a secret could leak by: fmt verbs,
// fmt on a containing struct, slog text and JSON handlers, and encoding/json.
func renderAll(t *testing.T, v any) string {
	t.Helper()
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%v|%+v|%#v|%s|%x|%X|%d|%q\n", v, v, v, v, v, v, v, v)
	wrapper := struct{ Field any }{v}
	fmt.Fprintf(&buf, "%v|%+v|%#v\n", wrapper, wrapper, wrapper)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "secret", v, "group", slog.GroupValue(slog.Any("inner", v)))
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "secret", v)
	j, err := json.Marshal(wrapper)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	buf.Write(j)
	return buf.String()
}

func TestRedaction(t *testing.T) {
	inviteSecret, _ := NewInviteSecret()
	mailbox, pairingKey := DeriveInviteKeys(inviteSecret)
	shareA, _ := NewSecretShare()
	shareB, _ := NewSecretShare()
	ps, err := DerivePairSecret(shareA, SlotA, shareB.KeyShare())
	if err != nil {
		t.Fatal(err)
	}
	keys := DerivePairKeys(ps)
	inv := Invite{Secret: inviteSecret, Host: "backupwithfriends.com", Port: 443}
	msg := testMessage(t)
	msg.KeyShare = shareA.KeyShare()
	dc, err := NewDeviceCode("backupwithfriends.com", 443)
	if err != nil {
		t.Fatal(err)
	}
	root := DeriveEnrolRoot(dc.Secret)

	cases := []struct {
		name        string
		v           any
		secret      []byte
		placeholder string
	}{
		{"InviteSecret", inviteSecret, inviteSecret[:], "(invite secret)"},
		{"PairingKey", pairingKey, pairingKey[:], "(pairing key)"},
		{"SecretShare", shareA, shareA[:], "(secret share)"},
		{"PairSecret", ps, ps[:], "(pair secret)"},
		{"EndpointKey", keys.EndpointKeyAToB, keys.EndpointKeyAToB[:], "(endpoint key)"},
		{"MailboxID", mailbox, mailbox[:], "(mailbox id)"},
		{"PairID", keys.PairID, keys.PairID[:], "(pair id)"},
		{"Invite", inv, inviteSecret[:], "bwf1:(secret)@backupwithfriends.com"},
		{"DeviceCodeSecret", dc.Secret, dc.Secret[:], "(connection code secret)"},
		{"DeviceCode", dc, dc.Secret[:], "bwfdev1:(secret)@backupwithfriends.com"},
		{"EnrolRoot", root, root[:], "(connection root)"},
		{"PairKeys/PairID", keys, keys.PairID[:], "(pair keys)"},
		{"PairKeys/AToB", keys, keys.EndpointKeyAToB[:], "(pair keys)"},
		{"PairKeys/BToA", keys, keys.EndpointKeyBToA[:], "(pair keys)"},
		{"PairKeys/PSK", keys, keys.WireGuardPSK[:], "(pair keys)"},
		// A message carries only the public key share, never the secret
		// share it came from.
		{"Message", msg, shareA[:], msg.KeyShare.String()},
	}
	for _, tc := range cases {
		out := renderAll(t, tc.v)
		if leaks(out, tc.secret) {
			t.Errorf("%s leaks its secret:\n%s", tc.name, out)
		}
		if !strings.Contains(out, tc.placeholder) {
			t.Errorf("%s output lacks the placeholder %q:\n%s", tc.name, tc.placeholder, out)
		}
	}
	// The invite's own string form must not leak the encoded secret.
	if strings.Contains(renderAll(t, inv), inv.SecretString()[len(InvitePrefix):len(InvitePrefix)+inviteSecretChars]) {
		t.Error("Invite leaks the base32 secret")
	}
	if inv.IsZero() || !(Invite{}).IsZero() {
		t.Error("Invite.IsZero")
	}

	// The explicit accessors do return the real values.
	if mailbox.Hex() != hex.EncodeToString(mailbox[:]) || keys.PairID.Hex() != hex.EncodeToString(keys.PairID[:]) {
		t.Error("Hex accessors")
	}
	if ps.Base64Secret() != base64.StdEncoding.EncodeToString(ps[:]) ||
		inviteSecret.Base64Secret() != base64.StdEncoding.EncodeToString(inviteSecret[:]) ||
		pairingKey.Base64Secret() != base64.StdEncoding.EncodeToString(pairingKey[:]) ||
		keys.EndpointKeyBToA.Base64Secret() != base64.StdEncoding.EncodeToString(keys.EndpointKeyBToA[:]) {
		t.Error("Base64Secret accessors")
	}
	if ps.IsZero() || !(PairSecret{}).IsZero() || pairingKey.IsZero() || mailbox.IsZero() || keys.PairID.IsZero() ||
		inviteSecret.IsZero() || shareA.IsZero() || keys.EndpointKeyAToB.IsZero() {
		t.Error("IsZero")
	}
}

// ---------------------------------------------------------------------------
// Word list (contracts §2.3)

// wordlistSHA256 pins the list. Changing the list changes the protocol:
// update docs/protocol.md together with this value.
const wordlistSHA256 = "4369eccb0d38a1e4575746f1aed982d7dc999205144a7bfaec3ce13b9eb56670"

func TestWordList(t *testing.T) {
	sum := sha256.Sum256([]byte(wordlistFile))
	if got := hex.EncodeToString(sum[:]); got != wordlistSHA256 {
		t.Errorf("wordlist.txt SHA-256 = %s; the list is part of the protocol", got)
	}
	if !strings.HasSuffix(wordlistFile, "\n") || strings.Contains(wordlistFile, "\r") || strings.Contains(wordlistFile, "\n\n") {
		t.Error("wordlist.txt must be lines ending in \\n, with no blank lines and no \\r")
	}
	if len(words) != 256 {
		t.Fatalf("%d words", len(words))
	}
	re := regexp.MustCompile(`^[a-z]{3,7}$`)
	seen := map[string]bool{}
	first4 := map[string]string{}
	for i, w := range words {
		if !re.MatchString(w) {
			t.Errorf("word %d %q is not 3 to 7 letters a-z", i, w)
		}
		if seen[w] {
			t.Errorf("duplicate %q", w)
		}
		seen[w] = true
		if i > 0 && words[i-1] >= w {
			t.Errorf("not sorted at %q", w)
		}
		if len(w) >= 4 {
			if o, ok := first4[w[:4]]; ok {
				t.Errorf("%q and %q share their first four letters", o, w)
			}
			first4[w[:4]] = w
		}
	}
	for _, a := range words {
		for _, b := range words {
			if a != b && strings.HasPrefix(b, a) {
				t.Errorf("%q is a prefix of %q", a, b)
			}
		}
	}
}

// TestWordListAccessor: WordList returns the pinned list (contracts
// §19.2.3), as a copy that a caller cannot use to change the phrase words.
func TestWordListAccessor(t *testing.T) {
	got := WordList()
	if len(got) != 256 || strings.Join(got, "\n")+"\n" != wordlistFile {
		t.Fatal("WordList differs from wordlist.txt")
	}
	got[0] = "changed"
	if words[0] == "changed" || WordList()[0] == "changed" {
		t.Fatal("WordList does not return a copy")
	}
}
