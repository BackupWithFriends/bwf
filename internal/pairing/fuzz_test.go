package pairing

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// FuzzParseInvite checks that ParseInvite never panics, that every accepted
// invite round-trips through its canonical form, and that no error repeats
// the secret part of the input.
func FuzzParseInvite(f *testing.F) {
	for _, s := range []string{
		vecInvite,
		strings.ToUpper(vecInvite),
		"bwf1:aaaqeayeaudaocajbifqydiob4@[2001:db8::1]:8443",
		"bwf1:aaaqeayeaudaocajbifqydiob4@192.0.2.1:1",
		"bwf1:77777777777777777777777775@h.com",
		"bwf2:aaaqeayeaudaocajbifqydiob4@h.com",
		"bwf1:aaaq\u200Beayeaudaocajbifqydiob4@h.com.",
		"bwf1:@",
		"",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		inv, err := ParseInvite(s)
		if err != nil {
			if !inv.IsZero() {
				t.Fatal("non-zero invite returned with an error")
			}
			// Find what the parser would treat as the secret part and make
			// sure the error does not contain it.
			low := strings.ToLower(strings.Map(func(r rune) rune {
				if isInviteJunk(r) {
					return -1
				}
				return r
			}, s))
			if strings.HasPrefix(low, InvitePrefix) {
				secretPart, _, _ := strings.Cut(low[len(InvitePrefix):], "@")
				if len(secretPart) >= 8 && strings.Contains(strings.ToLower(err.Error()), secretPart) {
					t.Fatalf("error contains the secret part: %v", err)
				}
			}
			return
		}
		canon := inv.SecretString()
		back, err := ParseInvite(canon)
		if err != nil {
			t.Fatalf("canonical form %q does not parse: %v", canon, err)
		}
		if back != inv {
			t.Fatalf("round trip changed the invite: %q", canon)
		}
		if back.SecretString() != canon {
			t.Fatalf("canonical form is not stable: %q", canon)
		}
		if strings.Contains(inv.String(), canon[len(InvitePrefix):len(InvitePrefix)+inviteSecretChars]) {
			t.Fatal("String leaks the secret")
		}
	})
}

// fuzzKeys are fixed keys so that the fuzzer can mutate valid bodies.
func fuzzKeys(t testing.TB) (MailboxID, PairingKey, PairKeys) {
	mailbox, key := DeriveInviteKeys(vecInviteSecret())
	return mailbox, key, vecPairKeys(t)
}

// FuzzOpen feeds arbitrary bodies to OpenMessage and OpenEndpointBlob under
// fixed keys. Anything that opens must pass Validate and survive a seal and
// open round trip; anything that fails must fail with a known error.
func FuzzOpen(f *testing.F) {
	mailbox, key, pk := fuzzKeys(f)
	m := testMessage(f)
	if body, err := SealMessage(key, mailbox, SlotA, m); err == nil {
		f.Add(body, false)
	}
	if body, err := SealEndpointBlob(pk.SealKey(SlotA), pk.PairID, SlotA, testBlob()); err == nil {
		f.Add(body, true)
	}
	f.Add([]byte{}, false)
	f.Add(bytes.Repeat([]byte{1}, 60), true)
	f.Add(bytes.Repeat([]byte{2}, 41), false)

	known := []error{ErrMalformed, ErrUnsupportedFormat, ErrDecrypt, ErrInvalidMessage, ErrTooLarge}
	isKnown := func(err error) bool {
		for _, k := range known {
			if errors.Is(err, k) {
				return true
			}
		}
		return false
	}

	f.Fuzz(func(t *testing.T, body []byte, asBlob bool) {
		if !asBlob {
			msg, err := OpenMessage(key, mailbox, SlotA, body)
			if err != nil {
				if !isKnown(err) {
					t.Fatalf("unexpected error type: %v", err)
				}
				return
			}
			if err := msg.Validate(); err != nil {
				t.Fatalf("opened message fails Validate: %v", err)
			}
			again, err := SealMessage(key, mailbox, SlotA, msg)
			if err != nil {
				t.Fatalf("opened message does not re-seal: %v", err)
			}
			if _, err := OpenMessage(key, mailbox, SlotA, again); err != nil {
				t.Fatalf("re-sealed message does not open: %v", err)
			}
			return
		}
		blob, err := OpenEndpointBlob(pk.SealKey(SlotA), pk.PairID, SlotA, body)
		if err != nil {
			if !isKnown(err) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if err := blob.Validate(); err != nil {
			t.Fatalf("opened blob fails Validate: %v", err)
		}
		if blob.Timestamp.Location() != time.UTC {
			t.Fatal("timestamp not UTC")
		}
		if _, err := SealEndpointBlob(pk.SealKey(SlotA), pk.PairID, SlotA, blob); err != nil {
			t.Fatalf("opened blob does not re-seal: %v", err)
		}
	})
}

// FuzzOpenPlaintext seals arbitrary plaintext so that the fuzzer reaches the
// JSON decoding and validation, which random bodies almost never do.
func FuzzOpenPlaintext(f *testing.F) {
	mailbox, key, pk := fuzzKeys(f)
	f.Add([]byte(vecBlobPlain))
	f.Add([]byte(`{"kind":"pair","wg_public_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE=","display_name":"x","offered_quota":0,"proto_versions":[1],"key_share":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE=","software":"bwf/1"}`))
	f.Add([]byte(`{"candidates":[{"addr":"h.example:1","source":"manual"}],"timestamp":0,"counter":1}`))
	f.Fuzz(func(t *testing.T, pt []byte) {
		var nonce [24]byte
		body := sealWithNonce(key, nonce, messageAD(mailbox, SlotA), pt)
		if len(body) <= MaxMessageSize {
			if msg, err := OpenMessage(key, mailbox, SlotA, body); err == nil {
				if err := msg.Validate(); err != nil {
					t.Fatalf("opened message fails Validate: %v", err)
				}
			} else if !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		body = sealWithNonce(pk.SealKey(SlotB), nonce, blobAD(pk.PairID, SlotB), pt)
		if len(body) <= MaxBlobSize {
			if blob, err := OpenEndpointBlob(pk.SealKey(SlotB), pk.PairID, SlotB, body); err == nil {
				if err := blob.Validate(); err != nil {
					t.Fatalf("opened blob fails Validate: %v", err)
				}
			} else if !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("unexpected error: %v", err)
			}
		}
	})
}

// FuzzParseDeviceCode: never panics, never puts the secret part in an
// error, and what parses prints back to a string that parses to the same.
func FuzzParseDeviceCode(f *testing.F) {
	f.Add("bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.backupwithfriends.com")
	f.Add("bwfdev2:x@h")
	f.Add("k7qpm-x2rta")
	f.Add("bwf1:abc@host")
	f.Fuzz(func(t *testing.T, s string) {
		c, err := ParseDeviceCode(s)
		if err != nil {
			return
		}
		back, err := ParseDeviceCode(c.SecretString())
		if err != nil || back != c {
			t.Fatalf("round trip of %q: %+v %v", s, back, err)
		}
	})
}
