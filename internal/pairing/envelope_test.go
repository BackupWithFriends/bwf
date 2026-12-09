package pairing

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

func testPublicKey(t testing.TB) tunnel.PublicKey {
	t.Helper()
	k, err := tunnel.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey()
}

func testMessage(t testing.TB) Message {
	t.Helper()
	share, err := NewSecretShare()
	if err != nil {
		t.Fatal(err)
	}
	return Message{
		Kind:          KindPair,
		PublicKey:     testPublicKey(t),
		DisplayName:   "Alice's NAS",
		OfferedQuota:  500_000_000_000,
		ProtoVersions: []int{1},
		KeyShare:      share.KeyShare(),
		Software:      "bwf/0.1.0",
	}
}

func messageEqual(a, b Message) bool {
	return a.Kind == b.Kind && a.PublicKey == b.PublicKey && a.DisplayName == b.DisplayName &&
		a.OfferedQuota == b.OfferedQuota && fmt.Sprint(a.ProtoVersions) == fmt.Sprint(b.ProtoVersions) &&
		a.KeyShare == b.KeyShare && a.Software == b.Software
}

func testInviteKeys(t testing.TB) (MailboxID, PairingKey) {
	t.Helper()
	s, err := NewInviteSecret()
	if err != nil {
		t.Fatal(err)
	}
	return DeriveInviteKeys(s)
}

func TestMessageRoundTrip(t *testing.T) {
	mailbox, key := testInviteKeys(t)
	m := testMessage(t)
	m.DisplayName = "  Alice's NAS \n" // sent and returned trimmed
	for _, slot := range []Slot{SlotA, SlotB} {
		body, err := SealMessage(key, mailbox, slot, m)
		if err != nil {
			t.Fatal(err)
		}
		got, err := OpenMessage(key, mailbox, slot, body)
		if err != nil {
			t.Fatalf("slot %s: %v", slot, err)
		}
		want := m
		want.DisplayName = "Alice's NAS"
		if !messageEqual(got, want) {
			t.Errorf("slot %s: round trip changed the message", slot)
		}
	}
	// Zero quota is valid.
	m.OfferedQuota = 0
	if _, err := SealMessage(key, mailbox, SlotA, m); err != nil {
		t.Errorf("zero quota: %v", err)
	}
	// Two seals of the same message differ (fresh nonce).
	b1, _ := SealMessage(key, mailbox, SlotA, m)
	b2, _ := SealMessage(key, mailbox, SlotA, m)
	if bytes.Equal(b1, b2) {
		t.Error("two seals gave the same body")
	}
}

func TestMessageRejections(t *testing.T) {
	mailbox, key := testInviteKeys(t)
	m := testMessage(t)
	body, err := SealMessage(key, mailbox, SlotA, m)
	if err != nil {
		t.Fatal(err)
	}

	otherMailbox, otherKey := testInviteKeys(t)
	if _, err := OpenMessage(otherKey, mailbox, SlotA, body); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := OpenMessage(key, mailbox, SlotB, body); !errors.Is(err, ErrDecrypt) {
		t.Errorf("reflection into slot b: %v", err)
	}
	if _, err := OpenMessage(key, otherMailbox, SlotA, body); !errors.Is(err, ErrDecrypt) {
		t.Errorf("other mailbox: %v", err)
	}
	if _, err := OpenMessage(key, mailbox, Slot('c'), body); err == nil {
		t.Error("invalid slot accepted")
	}
	// A message must not open as an endpoint blob even with the same key
	// bytes and ID bytes: the AD labels differ.
	if _, err := OpenEndpointBlob(EndpointKey(key), PairID(mailbox), SlotA, body); !errors.Is(err, ErrDecrypt) {
		t.Errorf("message opened as blob: %v", err)
	}

	// Flip every bit of every byte: byte 0 is the format, the rest must fail
	// authentication.
	for i := range body {
		for bit := 0; bit < 8; bit++ {
			b := bytes.Clone(body)
			b[i] ^= 1 << bit
			_, err := OpenMessage(key, mailbox, SlotA, b)
			want := ErrDecrypt
			if i == 0 {
				want = ErrUnsupportedFormat
			}
			if !errors.Is(err, want) {
				t.Fatalf("flip byte %d bit %d: %v, want %v", i, bit, err, want)
			}
		}
	}

	// Truncation.
	for _, n := range []int{0, 1, 25, 40} {
		if _, err := OpenMessage(key, mailbox, SlotA, body[:n]); !errors.Is(err, ErrMalformed) {
			t.Errorf("truncated to %d: %v", n, err)
		}
	}
	for _, n := range []int{41, len(body) - 1} {
		if _, err := OpenMessage(key, mailbox, SlotA, body[:n]); !errors.Is(err, ErrDecrypt) {
			t.Errorf("truncated to %d: %v", n, err)
		}
	}

	// Format byte 2.
	b := bytes.Clone(body)
	b[0] = 2
	_, err = OpenMessage(key, mailbox, SlotA, b)
	if !errors.Is(err, ErrUnsupportedFormat) ||
		err.Error() != "pairing message format 2 is not supported by this version of bwf (supports 1)" {
		t.Errorf("format 2: %v", err)
	}
	if ErrDecrypt.Error() != "could not decrypt the friend's pairing message (the invite is wrong, or the message was altered)" {
		t.Errorf("ErrDecrypt text changed: %q", ErrDecrypt)
	}

	// Over the size limit.
	if _, err := OpenMessage(key, mailbox, SlotA, make([]byte, MaxMessageSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversize: %v", err)
	}
}

func TestSizeLimits(t *testing.T) {
	var key [32]byte
	ad := []byte("ad")
	for _, limit := range []int{MaxMessageSize, MaxBlobSize} {
		pt := make([]byte, limit-41)
		body, err := sealRandom(key, ad, pt, limit)
		if err != nil || len(body) != limit {
			t.Errorf("limit %d: edge gave len %d, %v", limit, len(body), err)
		}
		if _, err := openSized(key, ad, body, limit, whatMessage); err != nil {
			t.Errorf("limit %d: open at the edge: %v", limit, err)
		}
		if _, err := sealRandom(key, ad, make([]byte, limit-40), limit); !errors.Is(err, ErrTooLarge) {
			t.Errorf("limit %d: one over: %v", limit, err)
		}
		if _, err := openSized(key, ad, make([]byte, limit+1), limit, whatMessage); !errors.Is(err, ErrTooLarge) {
			t.Errorf("limit %d: open one over: %v", limit, err)
		}
	}
}

func TestMessageValidation(t *testing.T) {
	mailbox, key := testInviteKeys(t)
	bad := map[string]func(m *Message){
		"kind":              func(m *Message) { m.Kind = "steal" },
		"zero key":          func(m *Message) { m.PublicKey = tunnel.PublicKey{} },
		"empty name":        func(m *Message) { m.DisplayName = "" },
		"blank name":        func(m *Message) { m.DisplayName = "   " },
		"65 code points":    func(m *Message) { m.DisplayName = strings.Repeat("é", 65) },
		"control char":      func(m *Message) { m.DisplayName = "Al\x07ice" },
		"newline inside":    func(m *Message) { m.DisplayName = "Al\nice" },
		"DEL":               func(m *Message) { m.DisplayName = "Al\x7fice" },
		"C1 control":        func(m *Message) { m.DisplayName = "Al\u0085ice" },
		"bidi override":     func(m *Message) { m.DisplayName = "Al\u202Eice" },
		"bidi isolate":      func(m *Message) { m.DisplayName = "Al\u2067ice" },
		"arabic mark":       func(m *Message) { m.DisplayName = "Al\u061Cice" },
		"LRM":               func(m *Message) { m.DisplayName = "Al\u200Eice" },
		"line separator":    func(m *Message) { m.DisplayName = "Al\u2028ice" },
		"invalid utf8":      func(m *Message) { m.DisplayName = "Al\xffice" },
		"quota too big":     func(m *Message) { m.OfferedQuota = 1 << 53 },
		"no versions":       func(m *Message) { m.ProtoVersions = nil },
		"17 versions":       func(m *Message) { m.ProtoVersions = make([]int, 17) },
		"version 0":         func(m *Message) { m.ProtoVersions = []int{0} },
		"version 65536":     func(m *Message) { m.ProtoVersions = []int{1, 65536} },
		"zero key share":    func(m *Message) { m.KeyShare = KeyShare{} },
		"empty software":    func(m *Message) { m.Software = "" },
		"long software":     func(m *Message) { m.Software = strings.Repeat("x", 65) },
		"software non-asci": func(m *Message) { m.Software = "bwf/ü" },
		"software newline":  func(m *Message) { m.Software = "bwf\n1" },
	}
	for name, mutate := range bad {
		m := testMessage(t)
		mutate(&m)
		if _, err := SealMessage(key, mailbox, SlotA, m); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: seal gave %v", name, err)
		}
	}
	good := map[string]func(m *Message){
		"64 code points": func(m *Message) { m.DisplayName = strings.Repeat("é", 64) },
		"emoji":          func(m *Message) { m.DisplayName = "Bob \U0001F600" },
		"max quota":      func(m *Message) { m.OfferedQuota = 1<<53 - 1 },
		"16 versions":    func(m *Message) { m.ProtoVersions = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 65535} },
		"replace":        func(m *Message) { m.Kind = KindReplace },
		"64 software":    func(m *Message) { m.Software = strings.Repeat("~", 64) },
	}
	for name, mutate := range good {
		m := testMessage(t)
		mutate(&m)
		body, err := SealMessage(key, mailbox, SlotA, m)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, err := OpenMessage(key, mailbox, SlotA, body); err != nil || !messageEqual(got, m) {
			t.Errorf("%s: open gave %v", name, err)
		}
	}
}

// sealRawMessage seals arbitrary plaintext as a slot a message, to test
// what OpenMessage does with JSON that SealMessage would never write.
func sealRawMessage(t *testing.T, key PairingKey, mailbox MailboxID, pt string) []byte {
	t.Helper()
	body, err := sealRandom(key, messageAD(mailbox, SlotA), []byte(pt), MaxMessageSize)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestMessageJSON(t *testing.T) {
	mailbox, key := testInviteKeys(t)
	pub := testPublicKey(t).String()
	share, _ := NewSecretShare()
	fields := []string{
		`"kind":"pair"`,
		`"wg_public_key":"` + pub + `"`,
		`"display_name":"Bob"`,
		`"offered_quota":0`,
		`"proto_versions":[1]`,
		`"key_share":"` + share.KeyShare().String() + `"`,
		`"software":"bwf/9.9"`,
	}
	obj := func(fs []string) string { return "{" + strings.Join(fs, ",") + "}" }

	// Unknown fields are ignored, wherever they are.
	withExtra := append([]string{`"future":{"x":[1,2]}`}, fields...)
	withExtra = append(withExtra, `"zzz":true`)
	if m, err := OpenMessage(key, mailbox, SlotA, sealRawMessage(t, key, mailbox, obj(withExtra))); err != nil || m.DisplayName != "Bob" {
		t.Errorf("unknown fields: %v", err)
	}

	// Each missing field is rejected, naming the field.
	for i := range fields {
		fs := append(append([]string{}, fields[:i]...), fields[i+1:]...)
		_, err := OpenMessage(key, mailbox, SlotA, sealRawMessage(t, key, mailbox, obj(fs)))
		if !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("missing field %d: %v", i, err)
		}
	}

	// Wrong types and values, without echoing the value.
	for _, tc := range []struct{ field, value string }{
		{"offered_quota", `-1`},
		{"offered_quota", `1.5`},
		{"offered_quota", `"5"`},
		{"offered_quota", `9007199254740992`},
		{"proto_versions", `["1"]`},
		{"wg_public_key", `"c2VjcmV0LXZhbHVlLWRvLW5vdC1lY2hv"`},
		{"key_share", `"c2VjcmV0LXZhbHVlLWRvLW5vdC1lY2hv"`},
		{"display_name", `"secretvalue\u202e"`},
		{"kind", `"secretvalue"`},
	} {
		fs := append([]string{}, fields...)
		for i, f := range fs {
			if strings.HasPrefix(f, `"`+tc.field+`"`) {
				fs[i] = `"` + tc.field + `":` + tc.value
			}
		}
		_, err := OpenMessage(key, mailbox, SlotA, sealRawMessage(t, key, mailbox, obj(fs)))
		if !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s=%s: %v", tc.field, tc.value, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s=%s: error does not name the field: %v", tc.field, tc.value, err)
		}
		if strings.Contains(err.Error(), "secretvalue") || strings.Contains(err.Error(), "secret\u202e") || strings.Contains(err.Error(), "c2Vj") {
			t.Errorf("%s: error echoes the value: %v", tc.field, err)
		}
	}

	for _, pt := range []string{``, `null`, `[]`, `"x"`, `{`, obj(fields) + `x`, obj(fields) + `{}`} {
		if _, err := OpenMessage(key, mailbox, SlotA, sealRawMessage(t, key, mailbox, pt)); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("plaintext %q: %v", pt, err)
		}
	}
}

// ---------------------------------------------------------------------------
// Endpoint blobs

func testPairKeys(t testing.TB) PairKeys {
	t.Helper()
	a, _ := NewSecretShare()
	b, _ := NewSecretShare()
	ps, err := DerivePairSecret(a, SlotA, b.KeyShare())
	if err != nil {
		t.Fatal(err)
	}
	return DerivePairKeys(ps)
}

func testBlob() EndpointBlob {
	return EndpointBlob{
		Candidates: []Candidate{
			{Addr: "198.51.100.7:41820", Source: SourceObserved},
			{Addr: "[2001:db8::7]:41820", Source: SourcePortmap},
			{Addr: "home.example.net:41820", Source: SourceManual},
		},
		Timestamp: time.Unix(1764790000, 0).UTC(),
		Counter:   1764790000123,
	}
}

func blobEqual(a, b EndpointBlob) bool {
	return fmt.Sprint(a.Candidates) == fmt.Sprint(b.Candidates) && a.Timestamp.Equal(b.Timestamp) && a.Counter == b.Counter
}

func TestBlobRoundTripAndRejections(t *testing.T) {
	k := testPairKeys(t)
	blob := testBlob()
	body, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, blob)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body)
	if err != nil || !blobEqual(got, blob) {
		t.Fatalf("round trip: %v %+v", err, got)
	}

	// Empty candidate list is valid and round-trips as [] (not null).
	empty := EndpointBlob{Timestamp: time.Unix(1, 0), Counter: 1}
	eb, err := SealEndpointBlob(k.SealKey(SlotB), k.PairID, SlotB, empty)
	if err != nil {
		t.Fatal(err)
	}
	if g, err := OpenEndpointBlob(k.SealKey(SlotB), k.PairID, SlotB, eb); err != nil || len(g.Candidates) != 0 {
		t.Errorf("empty blob: %v", err)
	}

	other := testPairKeys(t)
	for name, open := range map[string]func() error{
		"a-to-b key opening a b-written blob": func() error {
			_, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotB, eb)
			return err
		},
		"reflection (a-written read as b)": func() error {
			_, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotB, body)
			return err
		},
		"other pair id": func() error {
			_, err := OpenEndpointBlob(k.SealKey(SlotA), other.PairID, SlotA, body)
			return err
		},
		"other pairing's key": func() error {
			_, err := OpenEndpointBlob(other.SealKey(SlotA), k.PairID, SlotA, body)
			return err
		},
		"blob opened as a message": func() error {
			_, err := OpenMessage(PairingKey(k.SealKey(SlotA)), MailboxID(k.PairID), SlotA, body)
			return err
		},
	} {
		if err := open(); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for i := range body {
		for bit := 0; bit < 8; bit++ {
			b := bytes.Clone(body)
			b[i] ^= 1 << bit
			_, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b)
			want := ErrDecrypt
			if i == 0 {
				want = ErrUnsupportedFormat
			}
			if !errors.Is(err, want) {
				t.Fatalf("flip byte %d bit %d: %v", i, bit, err)
			}
		}
	}
	for _, n := range []int{0, 40} {
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body[:n]); !errors.Is(err, ErrMalformed) {
			t.Errorf("truncated to %d: %v", n, err)
		}
	}
	b := bytes.Clone(body)
	b[0] = 2
	if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b); !errors.Is(err, ErrUnsupportedFormat) ||
		!strings.HasPrefix(err.Error(), "endpoint blob format 2 ") {
		t.Errorf("format 2: %v", err)
	}
	if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, make([]byte, MaxBlobSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversize: %v", err)
	}
}

func TestBlobCandidates(t *testing.T) {
	k := testPairKeys(t)
	seal := func(c ...Candidate) error {
		b := EndpointBlob{Candidates: c, Timestamp: time.Unix(1764790000, 0), Counter: 5}
		_, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b)
		return err
	}
	ok := []Candidate{
		{"192.0.2.1:1", SourceObserved},
		{"[2001:db8::1]:65535", SourcePortmap},
		{"192.0.2.1:41820", SourceManual},
		{"[2001:db8::1]:41820", SourceManual},
		{"nas.example.org:41820", SourceManual},
		{"NAS.Example.org.:41820", SourceManual},
		{"localhost:41820", SourceManual},
	}
	for _, c := range ok {
		if err := seal(c); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := []Candidate{
		{"nas.example.org:41820", SourceObserved}, // names only for manual
		{"nas.example.org:41820", SourcePortmap},
		{"0.0.0.0:41820", SourceObserved},
		{"[::]:41820", SourceObserved},
		{"224.0.0.1:41820", SourceObserved},
		{"[ff02::1]:41820", SourceManual},
		{"192.0.2.1:0", SourceObserved},
		{"192.0.2.1:0", SourceManual},
		{"[::ffff:192.0.2.1]:41820", SourceObserved},
		{"[fe80::1%eth0]:41820", SourceObserved},
		{"[fe80::1%eth0]:41820", SourceManual},
		{"192.0.2.1", SourceObserved},
		{"2001:db8::1:41820", SourceManual},
		{"nas.example.org", SourceManual},
		{"nas.example.org:041820", SourceManual},
		{"nas.example.org:70000", SourceManual},
		{"nas_x.example.org:41820", SourceManual},
		{"1.2.3:41820", SourceManual},
		{":41820", SourceManual},
		{"192.0.2.1:41820", "stun"},
		{"192.0.2.1:41820", ""},
	}
	for _, c := range bad {
		err := seal(c)
		if !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%+v accepted: %v", c, err)
		} else if strings.Contains(err.Error(), c.Addr) && c.Addr != "" {
			t.Errorf("error echoes the address: %v", err)
		}
	}

	// 8 candidates fit, 9 do not.
	eight := make([]Candidate, 8)
	for i := range eight {
		eight[i] = Candidate{fmt.Sprintf("192.0.2.%d:41820", i+1), SourceObserved}
	}
	if err := seal(eight...); err != nil {
		t.Errorf("8 candidates: %v", err)
	}
	if err := seal(append(eight, ok[0])...); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("9 candidates: %v", err)
	}

	// The largest IP blob (8 full-length bracketed IPv6 candidates, longest
	// source name, largest counter) fits.
	big := EndpointBlob{Timestamp: time.Unix(1<<53-1, 0), Counter: 1<<53 - 1}
	for i := 0; i < 8; i++ {
		big.Candidates = append(big.Candidates, Candidate{
			Addr: fmt.Sprintf("[fdff:ffff:ffff:ffff:ffff:ffff:ffff:fff%x]:65535", i), Source: SourceObserved,
		})
	}
	body, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, big)
	if err != nil {
		t.Fatalf("largest IP blob: %v", err)
	}
	if len(body) > MaxBlobSize {
		t.Errorf("largest IP blob is %d bytes", len(body))
	}
	t.Logf("largest IP blob: %d of %d bytes", len(body), MaxBlobSize)

	// Long manual DNS names can exceed the limit: ErrTooLarge, not a panic.
	long := EndpointBlob{Timestamp: time.Unix(1, 0), Counter: 1}
	name := strings.Repeat(strings.Repeat("a", 60)+".", 4) + "com"
	for i := 0; i < 8; i++ {
		long.Candidates = append(long.Candidates, Candidate{Addr: name + ":41820", Source: SourceManual})
	}
	if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, long); !errors.Is(err, ErrTooLarge) {
		t.Errorf("long manual names: %v", err)
	}
}

func TestBlobFieldsAndJSON(t *testing.T) {
	k := testPairKeys(t)
	seal := func(b EndpointBlob) error {
		_, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b)
		return err
	}
	if err := seal(EndpointBlob{Timestamp: time.Unix(1, 0), Counter: 0}); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("counter 0: %v", err)
	}
	if err := seal(EndpointBlob{Timestamp: time.Unix(1, 0), Counter: 1 << 53}); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("counter 2^53: %v", err)
	}
	if err := seal(EndpointBlob{Counter: 1}); !errors.Is(err, ErrInvalidMessage) {
		t.Errorf("zero time.Time: %v", err)
	}

	raw := func(pt string) error {
		body, err := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), []byte(pt), MaxBlobSize)
		if err != nil {
			t.Fatal(err)
		}
		_, err = OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body)
		return err
	}
	if err := raw(`{"x":1,"candidates":[{"addr":"192.0.2.1:5","source":"observed","y":2}],"timestamp":1,"counter":2,"z":[]}`); err != nil {
		t.Errorf("unknown fields: %v", err)
	}
	for _, pt := range []string{
		`{"timestamp":1,"counter":2}`,
		`{"candidates":null,"timestamp":1,"counter":2}`,
		`{"candidates":[],"counter":2}`,
		`{"candidates":[],"timestamp":1}`,
		`{"candidates":[],"timestamp":-1,"counter":2}`,
		`{"candidates":[],"timestamp":1,"counter":-2}`,
		`{"candidates":[],"timestamp":1.5,"counter":2}`,
		`{"candidates":[{"addr":"192.0.2.1:5"}],"timestamp":1,"counter":2}`,
		`{"candidates":[{"source":"observed"}],"timestamp":1,"counter":2}`,
		`{"candidates":[{"addr":5,"source":"observed"}],"timestamp":1,"counter":2}`,
		`[]`,
		`{"candidates":[],"timestamp":1,"counter":2} trailing`,
	} {
		if err := raw(pt); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: %v", pt, err)
		}
	}
}

func TestCounters(t *testing.T) {
	now := time.UnixMilli(1764790000123)
	for _, tc := range []struct {
		last uint64
		now  time.Time
		want uint64
	}{
		{0, now, 1764790000123},
		{1764790000123, now, 1764790000124}, // same millisecond twice
		{1764790000500, now, 1764790000501}, // our clock went backwards
		{5, time.Unix(-10, 0), 6},           // clock before 1970
		{0, time.Time{}, 1},
	} {
		if got := NextCounter(tc.last, tc.now); got != tc.want {
			t.Errorf("NextCounter(%d, %v) = %d, want %d", tc.last, tc.now, got, tc.want)
		}
	}
	for _, tc := range []struct {
		last, got uint64
		want      error
	}{
		{0, 1, nil},
		{5, 6, nil},
		{5, 1 << 40, nil},
		{5, 5, ErrUnchanged},
		{0, 0, ErrUnchanged},
		{5, 4, ErrReplay},
		{5, 0, ErrReplay},
	} {
		if err := CheckCounter(tc.last, tc.got); err != tc.want {
			t.Errorf("CheckCounter(%d, %d) = %v, want %v", tc.last, tc.got, err, tc.want)
		}
	}
}

// TestBlobReplay walks through the replay rule from the reader's side.
func TestBlobReplay(t *testing.T) {
	k := testPairKeys(t)
	seal := func(counter uint64) []byte {
		b := testBlob()
		b.Counter = counter
		body, err := SealEndpointBlob(k.SealKey(SlotB), k.PairID, SlotB, b)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	old, cur := seal(100), seal(200)
	var last uint64
	accept := func(body []byte) error {
		b, err := OpenEndpointBlob(k.SealKey(SlotB), k.PairID, SlotB, body)
		if err != nil {
			return err
		}
		if err := CheckCounter(last, b.Counter); err != nil {
			return err
		}
		last = b.Counter
		return nil
	}
	if err := accept(old); err != nil {
		t.Fatal(err)
	}
	if err := accept(cur); err != nil {
		t.Fatal(err)
	}
	if err := accept(cur); err != ErrUnchanged {
		t.Errorf("same blob again: %v", err)
	}
	if err := accept(old); err != ErrReplay {
		t.Errorf("replayed old blob: %v", err)
	}
	if last != 200 {
		t.Errorf("last = %d", last)
	}
}

func TestNegotiateVersion(t *testing.T) {
	for _, tc := range []struct {
		ours, theirs []int
		want         int
	}{
		{[]int{1}, []int{1}, 1},
		{[]int{1, 2, 3}, []int{2, 3, 4}, 3},
		{[]int{3, 1}, []int{1, 3}, 3},
		{[]int{1, 5}, []int{5, 1, 2}, 5},
	} {
		got, err := NegotiateVersion(tc.ours, tc.theirs)
		if err != nil || got != tc.want {
			t.Errorf("NegotiateVersion(%v, %v) = %d, %v", tc.ours, tc.theirs, got, err)
		}
	}
	for _, tc := range [][2][]int{{{1}, {2}}, {nil, {1}}, {{1}, nil}, {{}, {}}} {
		_, err := NegotiateVersion(tc[0], tc[1])
		var ve *VersionError
		if !errors.As(err, &ve) || ve.Protocol != "pair protocol" {
			t.Errorf("NegotiateVersion(%v, %v) = %v", tc[0], tc[1], err)
		}
	}
	_, err := NegotiateVersion([]int{1}, []int{2})
	want := "no common pair protocol version: this server supports [1], the friend's server supports [2]; update the older server"
	if err == nil || err.Error() != want {
		t.Errorf("error = %v", err)
	}
}

func TestVerificationPhrase(t *testing.T) {
	for i := 0; i < 50; i++ {
		a, b := testPublicKey(t), testPublicKey(t)
		p1, err1 := VerificationPhrase(a, b)
		p2, err2 := VerificationPhrase(b, a)
		if err1 != nil || err2 != nil || p1 != p2 {
			t.Fatalf("phrase depends on order: %q / %q (%v, %v)", p1, p2, err1, err2)
		}
		if n := len(strings.Split(p1, " ")); n != VerificationWords {
			t.Fatalf("phrase %q has %d words", p1, n)
		}
	}
	a := testPublicKey(t)
	if _, err := VerificationPhrase(a, a); err == nil {
		t.Error("equal keys accepted")
	}
}

func TestSlots(t *testing.T) {
	if SlotA.Other() != SlotB || SlotB.Other() != SlotA || SlotA.String() != "a" || SlotB.String() != "b" {
		t.Error("slot basics")
	}
	for _, s := range []string{"a", "b"} {
		if sl, err := ParseSlot(s); err != nil || sl.String() != s {
			t.Errorf("ParseSlot(%q) = %v, %v", s, sl, err)
		}
	}
	for _, s := range []string{"", "A", "c", "ab"} {
		if _, err := ParseSlot(s); err == nil {
			t.Errorf("ParseSlot(%q) succeeded", s)
		}
	}
	if Slot(0).Valid() || Slot('c').String() != "invalid slot" {
		t.Error("invalid slot")
	}
	defer func() {
		if recover() == nil {
			t.Error("Other on an invalid slot did not panic")
		}
	}()
	Slot('c').Other()
}

func TestSecretShareParse(t *testing.T) {
	s, _ := NewSecretShare()
	got, err := ParseSecretShare(s.Base64Secret())
	if err != nil || got != s {
		t.Fatalf("round trip: %v", err)
	}
	var raw [33]byte
	rand.Read(raw[:])
	for _, bad := range []string{"", "!!!", base64.StdEncoding.EncodeToString(raw[:31]), base64.StdEncoding.EncodeToString(raw[:])} {
		_, err := ParseSecretShare(bad)
		if err == nil {
			t.Errorf("ParseSecretShare(%q) succeeded", bad)
		} else if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("error echoes the input")
		}
		if _, err := ParseKeyShare(bad); err == nil {
			t.Errorf("ParseKeyShare(%q) succeeded", bad)
		}
	}
	k := s.KeyShare()
	if got, err := ParseKeyShare(k.String()); err != nil || got != k {
		t.Fatalf("key share round trip: %v", err)
	}
}
