package pairing

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// sealRawAt seals arbitrary plaintext for a slot, to test what OpenMessage
// does with JSON that SealMessage would never write.
func sealRawAt(t *testing.T, key PairingKey, mailbox MailboxID, slot Slot, pt string) []byte {
	t.Helper()
	body, err := sealRandom(key, messageAD(mailbox, slot), []byte(pt), MaxMessageSize)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestReplaceMessageFields: the two M7 fields (contracts §22.7.1) round
// trip in their slots and are refused everywhere else, without echoing
// the value.
func TestReplaceMessageFields(t *testing.T) {
	mailbox, key := testInviteKeys(t)
	proof := bytes.Repeat([]byte{0xab}, ReplaceProofSize)

	// Slot a of a replace message: replace_proof_required round trips.
	a := testMessage(t)
	a.Kind, a.ReplaceProofRequired = KindReplace, true
	body, err := SealMessage(key, mailbox, SlotA, a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenMessage(key, mailbox, SlotA, body)
	if err != nil || !got.ReplaceProofRequired || got.ReplaceProof != nil {
		t.Fatalf("slot a: %+v, %v", got, err)
	}

	// Slot b of a replace message: replace_proof round trips.
	b := testMessage(t)
	b.Kind, b.ReplaceProof = KindReplace, proof
	body, err = SealMessage(key, mailbox, SlotB, b)
	if err != nil {
		t.Fatal(err)
	}
	got, err = OpenMessage(key, mailbox, SlotB, body)
	if err != nil || !bytes.Equal(got.ReplaceProof, proof) || got.ReplaceProofRequired {
		t.Fatalf("slot b: %+v, %v", got, err)
	}

	// A plain pair or replace message has neither field on the wire.
	plain := testMessage(t)
	body, _ = SealMessage(key, mailbox, SlotA, plain)
	got, err = OpenMessage(key, mailbox, SlotA, body)
	if err != nil || got.ReplaceProofRequired || got.ReplaceProof != nil {
		t.Fatalf("plain: %+v, %v", got, err)
	}

	bad := []struct {
		name string
		slot Slot
		m    func() Message
	}{
		{"pair with proof", SlotB, func() Message { m := testMessage(t); m.ReplaceProof = proof; return m }},
		{"pair with required", SlotA, func() Message { m := testMessage(t); m.ReplaceProofRequired = true; return m }},
		{"short proof", SlotB, func() Message { m := testMessage(t); m.Kind, m.ReplaceProof = KindReplace, proof[:63]; return m }},
		{"long proof", SlotB, func() Message {
			m := testMessage(t)
			m.Kind, m.ReplaceProof = KindReplace, append(bytes.Clone(proof), 1)
			return m
		}},
		{"required in slot b", SlotB, func() Message { m := testMessage(t); m.Kind, m.ReplaceProofRequired = KindReplace, true; return m }},
		{"proof in slot a", SlotA, func() Message { m := testMessage(t); m.Kind, m.ReplaceProof = KindReplace, proof; return m }},
	}
	for _, c := range bad {
		if _, err := SealMessage(key, mailbox, c.slot, c.m()); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: SealMessage = %v, want ErrInvalidMessage", c.name, err)
		}
	}

	// The same on the receiving side, from raw JSON.
	pub := testPublicKey(t).String()
	share, _ := NewSecretShare()
	base := `"wg_public_key":"` + pub + `","display_name":"Bob","offered_quota":1,"proto_versions":[1],"key_share":"` + share.KeyShare().String() + `","software":"bwf/0.1.0"`
	secret := "q83vq83vq83vq83v" // base64 of 0xab bytes, a recognisable prefix
	raw := []struct {
		name string
		slot Slot
		json string
	}{
		{"pair with proof", SlotB, `{"kind":"pair",` + base + `,"replace_proof":"` + strings.Repeat("q", 86) + `=="}`},
		{"not base64", SlotB, `{"kind":"replace",` + base + `,"replace_proof":"` + secret + `!!"}`},
		{"short proof", SlotB, `{"kind":"replace",` + base + `,"replace_proof":"` + secret + `"}`},
		{"required in slot b", SlotB, `{"kind":"replace",` + base + `,"replace_proof_required":true}`},
		{"proof in slot a", SlotA, `{"kind":"replace",` + base + `,"replace_proof":"` + strings.Repeat("q", 86) + `=="}`},
		{"pair with required", SlotA, `{"kind":"pair",` + base + `,"replace_proof_required":true}`},
	}
	for _, c := range raw {
		_, err := OpenMessage(key, mailbox, c.slot, sealRawAt(t, key, mailbox, c.slot, c.json))
		if !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: OpenMessage = %v, want ErrInvalidMessage", c.name, err)
			continue
		}
		if !strings.Contains(err.Error(), "invalid replace_proof") || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "qqqq") {
			t.Errorf("%s: error %q (must name the field only)", c.name, err)
		}
	}
	// replace_proof_required: false in slot b is harmless.
	if _, err := OpenMessage(key, mailbox, SlotB, sealRawAt(t, key, mailbox, SlotB, `{"kind":"replace",`+base+`,"replace_proof_required":false}`)); err != nil {
		t.Errorf("required false in slot b: %v", err)
	}
}

// TestRetiredBlob: the retired field (contracts §22.7.2).
func TestRetiredBlob(t *testing.T) {
	k := testPairKeys(t)
	for _, v := range []string{RetiredUnpaired, RetiredReplaced} {
		b := EndpointBlob{Candidates: []Candidate{}, Timestamp: time.Unix(1764790000, 0).UTC(), Counter: 7, Retired: v}
		body, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b)
		if err != nil {
			t.Fatal(err)
		}
		got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body)
		if err != nil || got.Retired != v || len(got.Candidates) != 0 {
			t.Errorf("%s: %+v, %v", v, got, err)
		}
		// The counter rule applies as to any blob: an older one after it
		// is a replay.
		if err := CheckCounter(got.Counter, 6); !errors.Is(err, ErrReplay) {
			t.Errorf("an older blob after a retired one: %v", err)
		}
	}
	// An ordinary blob has no retired field on the wire.
	b := testBlob()
	body, _ := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b)
	pt, err := openSized(k.SealKey(SlotA), blobAD(k.PairID, SlotA), body, MaxBlobSize, whatBlob)
	if err != nil || strings.Contains(string(pt), "retired") {
		t.Errorf("ordinary blob: %s, %v", pt, err)
	}

	// Refused: candidates with retired, an unknown value, an empty value.
	withCands := testBlob()
	withCands.Retired = RetiredUnpaired
	if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, withCands); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("retired with candidates sealed: %v", err)
	}
	unknown := EndpointBlob{Candidates: []Candidate{}, Timestamp: time.Unix(1, 0), Counter: 1, Retired: "gone"}
	if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, unknown); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("unknown retired sealed: %v", err)
	}
	for _, raw := range []string{
		`{"candidates":[],"timestamp":1,"counter":2,"retired":"gone"}`,
		`{"candidates":[],"timestamp":1,"counter":2,"retired":""}`,
		`{"candidates":[{"addr":"198.51.100.7:1","source":"observed"}],"timestamp":1,"counter":2,"retired":"unpaired"}`,
	} {
		body, err := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), []byte(raw), MaxBlobSize)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body); !errors.Is(err, ErrInvalidMessage) || !strings.Contains(err.Error(), "invalid retired") {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
