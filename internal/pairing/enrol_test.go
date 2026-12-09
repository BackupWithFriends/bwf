package pairing

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// Known answers of contracts §29.6 (the device code) and §24.19.4 (the
// device secret). If the implementation disagrees, the contract says to
// stop and report rather than change the vectors.
const (
	vecDeviceCode   = "bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.backupwithfriends.com"
	vecEnrolRoot    = "3dbe7709e4679a7a73d4fd97a94a99e15749682de7655387e4068b0567ff8f43"
	vecEnrolMailbox = "5c198441eb9eb3e9e107574b96eb19f55aeae24a4470912ef87459638cff4711"
	vecEnrolKey     = "6ade9b83d6adbada64d09a9168793f8ac086e315358bf83adc699ff7f11c1a06"
	vecEnrolShareA  = "675dd574ed7789310b3d2e7681f3790b466c773b1521fecf36577958371ea52f"
	vecEnrolShareB  = "605a725d2a4adfeeb1a29e17edd621c1b7593ee8cdbc44ac6c4ab6e2f805d23c"
	vecDevSecret    = "0cac9036aa7b5609e6210b98af2517d52b0fd1eb17a1a42adff6e8de30b9775a"
	vecDevPairID    = "7b2615789e115f368e5c9c0ca999e097574581814b85239253a0e635a9b6a941"
	vecDevEPAB      = "58bdffd3781a426add00301a50454e59ee01ce5c4bbb7fead6fd41d717f91615"
	vecDevEPBA      = "40e92654a86894651d0737eedf55ea647c593840adf5c66695aec9eb049fd10b"
	vecDevPSK       = "4be194c40d57d6a769a5a842b4edf1ea73044886ca633ea7223137b81b93ec57"
	vecPairContrast = "3a4161116446ac40e4da1442f2547babc9ca387cb4800aa7b18927318aaaa51b"
)

// vecSecret is the vector's secret: the bytes 0x40 to 0x5f.
func vecSecret() DeviceCodeSecret {
	var s DeviceCodeSecret
	copy(s[:], counting(0x40, 32))
	return s
}

func mustCode(t *testing.T, s string) DeviceCode {
	t.Helper()
	c, err := ParseDeviceCode(s)
	if err != nil {
		t.Fatalf("ParseDeviceCode: %v", err)
	}
	return c
}

// testKeys are the keys of a fresh code.
func testKeys(t *testing.T) (MailboxID, PairingKey) {
	t.Helper()
	c, err := NewDeviceCode("rv.example.org", 443)
	if err != nil {
		t.Fatal(err)
	}
	return DeriveEnrolKeys(DeriveEnrolRoot(c.Secret))
}

func TestEnrolVectors(t *testing.T) {
	c := DeviceCode{Secret: vecSecret(), Host: DefaultRendezvousHost, Port: 443}
	if c.SecretString() != vecDeviceCode {
		t.Fatalf("code %s", c.SecretString())
	}
	if got := mustCode(t, strings.ToUpper(vecDeviceCode)); got != c {
		t.Fatalf("parsed %+v", got)
	}
	root := DeriveEnrolRoot(c.Secret)
	if got := hex.EncodeToString(root[:]); got != vecEnrolRoot {
		t.Fatalf("connection root %s, want %s", got, vecEnrolRoot)
	}
	mb, key := DeriveEnrolKeys(root)
	if mb.Hex() != vecEnrolMailbox {
		t.Fatalf("mailbox_id %s", mb.Hex())
	}
	if got := hex.EncodeToString(key[:]); got != vecEnrolKey {
		t.Fatalf("enrol_key %s", got)
	}
	// The independent HKDF reference (the info strings are spelt out here).
	sec := vecSecret()
	if got := refHKDF(t, sec[:], "bwf-enrol-root-v2", 32); !bytes.Equal(got, root[:]) {
		t.Fatal("root info string differs from the contract")
	}
	if got := refHKDF(t, root[:], "bwf-enrol-mailbox-id-v1", 32); !bytes.Equal(got, mb[:]) {
		t.Fatal("mailbox info string differs from the contract")
	}
	if got := refHKDF(t, root[:], "bwf-enrol-key-v1", 32); !bytes.Equal(got, key[:]) {
		t.Fatal("connect key info string differs from the contract")
	}
	// A device code's mailbox never equals an invite's of the same bytes.
	var inv InviteSecret
	copy(inv[:], sec[:])
	if imb, _ := DeriveInviteKeys(inv); imb == mb {
		t.Fatal("connection code and invite share a mailbox")
	}
	ad := enrolAD(mb, SlotA)
	wantAD := mustHex(t, "6277662d656e726f6c2d6d7367"+"00"+"01"+"61"+vecEnrolMailbox)
	if len(ad) != 48 || !bytes.Equal(ad, wantAD) {
		t.Fatalf("ad %x", ad)
	}
}

func TestDeviceSecretVectors(t *testing.T) {
	var a, b SecretShare
	copy(a[:], counting(0x60, 32))
	copy(b[:], counting(0xa0, 32))
	if got := hex.EncodeToString(a.KeyShare().bytes()); got != vecEnrolShareA {
		t.Fatalf("key_share_a %s", got)
	}
	if got := hex.EncodeToString(b.KeyShare().bytes()); got != vecEnrolShareB {
		t.Fatalf("key_share_b %s", got)
	}
	dsA, err := DeriveDeviceSecret(a, SlotA, b.KeyShare())
	if err != nil {
		t.Fatal(err)
	}
	dsB, err := DeriveDeviceSecret(b, SlotB, a.KeyShare())
	if err != nil {
		t.Fatal(err)
	}
	if dsA != dsB || hex.EncodeToString(dsA[:]) != vecDevSecret {
		t.Fatalf("client secret %x / %x", dsA[:], dsB[:])
	}
	k := DerivePairKeys(dsA)
	for name, pair := range map[string][2]string{
		"pair_id":  {k.PairID.Hex(), vecDevPairID},
		"a->b":     {hex.EncodeToString(k.EndpointKeyAToB[:]), vecDevEPAB},
		"b->a":     {hex.EncodeToString(k.EndpointKeyBToA[:]), vecDevEPBA},
		"wg_psk":   {hex.EncodeToString(k.WireGuardPSK[:]), vecDevPSK},
		"contrast": {mustPairSecretHex(t, a, b), vecPairContrast},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s = %s, want %s", name, pair[0], pair[1])
		}
	}
	// A device secret never equals the pair secret of the same shares.
	if hex.EncodeToString(dsA[:]) == vecPairContrast {
		t.Fatal("client secret equals the pair secret")
	}
	// An all-zero X25519 result fails as in §2.1.
	if _, err := DeriveDeviceSecret(a, SlotA, KeyShare{}); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("low-order share: %v", err)
	}
}

func (k KeyShare) bytes() []byte { return k[:] }

func mustPairSecretHex(t *testing.T, a, b SecretShare) string {
	ps, err := DerivePairSecret(a, SlotA, b.KeyShare())
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(ps[:])
}

func TestParseDeviceCode(t *testing.T) {
	secret := strings.SplitN(strings.TrimPrefix(vecDeviceCode, DeviceCodePrefix), "@", 2)[0]
	ok := []struct {
		in, host string
		port     uint16
	}{
		{vecDeviceCode, DefaultRendezvousHost, 443},
		{"  " + strings.ToUpper(vecDeviceCode) + "\n", DefaultRendezvousHost, 443},
		{"bwfdev1:" + secret[:20] + "\u200b" + secret[20:] + "@rv.example.org", "rv.example.org", 443},
		{"bwfdev1:" + secret + "@RV.Example.org:8443", "rv.example.org", 8443},
		{"bwfdev1:" + secret + "@[2001:db8::1]:8443", "2001:db8::1", 8443},
		{"bwfdev1:" + secret + "@127.0.0.1:9000", "127.0.0.1", 9000},
	}
	for _, c := range ok {
		code, err := ParseDeviceCode(c.in)
		if err != nil || code.Secret != vecSecret() || code.Host != c.host || code.Port != c.port {
			t.Errorf("ParseDeviceCode(%q) = %+v %v", c.in, code, err)
		}
	}
	bad := map[string]error{
		"":                                  ErrNotDeviceCode,
		"hello":                             ErrNotDeviceCode,
		"bwfdev1:" + secret:                 ErrInvalidDeviceCode,
		"bwfdev1:" + secret + "@":           ErrInvalidDeviceCode,
		"bwfdev1:" + secret[1:] + "@host":   ErrInvalidDeviceCode,
		"bwfdev1:" + secret[:51] + "r@host": ErrInvalidDeviceCode, // a non-canonical last character
		"bwfdev1:" + secret + "@bad_host":   ErrInvalidDeviceCode,
		"bwfdev1:" + secret + "@host:99999": ErrInvalidDeviceCode,
		"bwfdev1:" + secret + "\u00e9@host": ErrInvalidDeviceCode,
		"k7qpm-x2rta":                       ErrOldDeviceCode,
		"k7qpm-x2rta@rv.example.org":        ErrOldDeviceCode,
		"bwf1:abc@host":                     ErrIsInvite,
		" BWF1:XYZ@rv.example.org":          ErrIsInvite,
	}
	for in, want := range bad {
		_, err := ParseDeviceCode(in)
		if !errors.Is(err, want) {
			t.Errorf("ParseDeviceCode(%q) = %v, want %v", in, err, want)
			continue
		}
		if strings.Contains(err.Error(), secret[:10]) || strings.Contains(err.Error(), "bad_host") || strings.Contains(err.Error(), "99999") {
			t.Errorf("error for %q contains the input: %v", in, err)
		}
	}
	var ve *DeviceCodeVersionError
	if _, err := ParseDeviceCode("bwfdev2:" + secret + "@host"); !errors.As(err, &ve) || ve.Got != 2 ||
		!strings.Contains(err.Error(), "update bwf on this computer") {
		t.Errorf("bwfdev2: %v", err)
	}
	// A device code is not an invite on the box side either.
	if _, err := ParseInvite(vecDeviceCode); !errors.Is(err, ErrNotInvite) {
		t.Fatalf("ParseInvite(connection code) = %v", err)
	}
}

func TestDeviceCodeRoundTrip(t *testing.T) {
	seen := map[DeviceCodeSecret]bool{}
	for range 200 {
		for _, hp := range []struct {
			h string
			p uint16
		}{{DefaultRendezvousHost, 443}, {"rv.example.org", 8443}, {"2001:db8::1", 9000}} {
			c, err := NewDeviceCode(hp.h, hp.p)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseDeviceCode(c.SecretString())
			if err != nil || got != c {
				t.Fatalf("round trip with %s: %v", hp.h, err)
			}
			seen[c.Secret] = true
		}
	}
	if len(seen) != 600 {
		t.Fatalf("codes repeat: %d distinct of 600", len(seen))
	}
	if _, err := NewDeviceCode("bad_host", 443); err == nil {
		t.Fatal("a code for a bad host")
	}
}

func TestEnrolSecretsRedacted(t *testing.T) {
	c := mustCode(t, vecDeviceCode)
	r := DeriveEnrolRoot(c.Secret)
	secret := strings.SplitN(strings.TrimPrefix(vecDeviceCode, DeviceCodePrefix), "@", 2)[0]
	for _, v := range []any{c, c.Secret, r, &c, &r} {
		var buf bytes.Buffer
		l := slog.New(slog.NewTextHandler(&buf, nil))
		l.Info("x", "v", v)
		js, _ := json.Marshal(v)
		for _, out := range []string{fmt.Sprint(v), fmt.Sprintf("%v %+v %#v %s %x %q", v, v, v, v, v, v), buf.String(), string(js)} {
			if strings.Contains(out, secret[:12]) || strings.Contains(strings.ToLower(out), "4041424344") ||
				strings.Contains(out, hex.EncodeToString(r[:4])) {
				t.Fatalf("secret leaked: %s", out)
			}
		}
	}
	if c.String() != "bwfdev1:(secret)@rv.backupwithfriends.com" {
		t.Fatalf("String %q", c.String())
	}
}

// enrolPair builds a box message (slot a) and a device message (slot b).
func enrolPair(t *testing.T) (EnrolMessage, EnrolMessage) {
	t.Helper()
	box := tunnelKey(t)
	dev := tunnelKey(t)
	sa, _ := NewSecretShare()
	sb, _ := NewSecretShare()
	a := EnrolMessage{Role: EnrolRoleBox, PublicKey: box, DisplayName: "Server A", DeviceName: "Client A",
		ProtoVersions: []int{1}, KeyShare: sa.KeyShare(), Software: "bwf/test"}
	b := EnrolMessage{Role: EnrolRoleDevice, PublicKey: dev, ProtoVersions: []int{1}, KeyShare: sb.KeyShare(),
		Software: "bwf/test", OS: "linux", Arch: "amd64"}
	return a, b
}

func tunnelKey(t *testing.T) tunnel.PublicKey {
	t.Helper()
	k, err := tunnel.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey()
}

func TestEnrolMessages(t *testing.T) {
	mb, key := testKeys(t)
	a, b := enrolPair(t)
	bodyA, err := SealEnrolMessage(key, mb, SlotA, a)
	if err != nil {
		t.Fatal(err)
	}
	gotA, err := OpenEnrolMessage(key, mb, SlotA, bodyA)
	if err != nil || gotA.DeviceName != "Client A" || gotA.DisplayName != "Server A" || gotA.PublicKey != a.PublicKey {
		t.Fatalf("slot a round trip: %+v %v", gotA, err)
	}
	bodyB, err := SealEnrolMessage(key, mb, SlotB, b)
	if err != nil {
		t.Fatal(err)
	}
	gotB, err := OpenEnrolMessage(key, mb, SlotB, bodyB)
	if err != nil || gotB.OS != "linux" || gotB.Arch != "amd64" || gotB.KeyShare != b.KeyShare {
		t.Fatalf("slot b round trip: %+v %v", gotB, err)
	}
	// Wrong slot (associated data), wrong key, wrong mailbox.
	if _, err := OpenEnrolMessage(key, mb, SlotB, bodyA); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("slot a read as b: %v", err)
	}
	other, okey := testKeys(t)
	if _, err := OpenEnrolMessage(okey, mb, SlotA, bodyA); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := OpenEnrolMessage(key, other, SlotA, bodyA); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong mailbox: %v", err)
	}
	// Fields per slot and role per slot.
	for name, mut := range map[string]func(*EnrolMessage, *EnrolMessage){
		"a role client":   func(a, b *EnrolMessage) { a.Role = EnrolRoleDevice },
		"b role server":   func(a, b *EnrolMessage) { b.Role = EnrolRoleBox },
		"a with os":       func(a, b *EnrolMessage) { a.OS = "linux" },
		"b with name":     func(a, b *EnrolMessage) { b.DeviceName = "x" },
		"b no os":         func(a, b *EnrolMessage) { b.OS = "" },
		"b bad arch":      func(a, b *EnrolMessage) { b.Arch = "AMD64" },
		"a no client":     func(a, b *EnrolMessage) { a.DeviceName = "" },
		"no versions":     func(a, b *EnrolMessage) { a.ProtoVersions = nil; b.ProtoVersions = nil },
		"zero key share":  func(a, b *EnrolMessage) { a.KeyShare = KeyShare{}; b.KeyShare = KeyShare{} },
		"bad software":    func(a, b *EnrolMessage) { a.Software = ""; b.Software = "" },
		"zero public key": func(a, b *EnrolMessage) { a.PublicKey = tunnel.PublicKey{}; b.PublicKey = tunnel.PublicKey{} },
	} {
		a2, b2 := a, b
		mut(&a2, &b2)
		_, errA := SealEnrolMessage(key, mb, SlotA, a2)
		_, errB := SealEnrolMessage(key, mb, SlotB, b2)
		if !errors.Is(errA, ErrInvalidMessage) && !errors.Is(errB, ErrInvalidMessage) {
			t.Errorf("%s: sealed without error (%v, %v)", name, errA, errB)
		}
	}
	// Missing fields and fields in the wrong slot, on the open side.
	for name, js := range map[string]string{
		"missing kind":     `{"role":"box","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s"}`,
		"wrong kind":       `{"kind":"pair","role":"box","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s"}`,
		"os in slot a":     `{"kind":"enrol","role":"box","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s","os":"linux"}`,
		"missing client":   `{"kind":"enrol","role":"box","wg_public_key":"%s","display_name":"B","proto_versions":[1],"key_share":"%s","software":"s"}`,
		"missing role":     `{"kind":"enrol","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s"}`,
		"role client in a": `{"kind":"enrol","role":"device","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s"}`,
	} {
		pt := fmt.Sprintf(js, a.PublicKey.String(), a.KeyShare.String())
		body, err := sealRandom(key, enrolAD(mb, SlotA), []byte(pt), MaxMessageSize)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenEnrolMessage(key, mb, SlotA, body); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Unknown fields are ignored.
	pt := fmt.Sprintf(`{"kind":"enrol","role":"box","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1,2],"key_share":"%s","software":"s","future":1}`,
		a.PublicKey.String(), a.KeyShare.String())
	body, _ := sealRandom(key, enrolAD(mb, SlotA), []byte(pt), MaxMessageSize)
	if _, err := OpenEnrolMessage(key, mb, SlotA, body); err != nil {
		t.Fatalf("unknown field: %v", err)
	}
	// Size limit.
	if _, err := OpenEnrolMessage(key, mb, SlotA, make([]byte, MaxMessageSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	big := a
	big.ProtoVersions = make([]int, 16)
	for i := range big.ProtoVersions {
		big.ProtoVersions[i] = 1
	}
	if _, err := SealEnrolMessage(key, mb, SlotA, big); err != nil {
		t.Fatalf("16 versions: %v", err)
	}
}

// TestEnrolAndPairingLabels: a pairing message never opens as an enrolment
// message under the same key, mailbox and slot, and the reverse.
func TestEnrolAndPairingLabels(t *testing.T) {
	mb, key := testKeys(t)
	a, _ := enrolPair(t)
	enrolBody, err := SealEnrolMessage(key, mb, SlotA, a)
	if err != nil {
		t.Fatal(err)
	}
	pm := Message{Kind: KindPair, PublicKey: a.PublicKey, DisplayName: "Server A", ProtoVersions: []int{1},
		KeyShare: a.KeyShare, Software: "bwf/test"}
	pairBody, err := SealMessage(key, mb, SlotA, pm)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenMessage(key, mb, SlotA, enrolBody); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("connection opened as pairing: %v", err)
	}
	if _, err := OpenEnrolMessage(key, mb, SlotA, pairBody); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("pairing opened as connection: %v", err)
	}
	// Nor as an endpoint blob.
	if _, err := OpenEndpointBlob(EndpointKey(key), PairID(mb), SlotA, enrolBody, BlobOptions{DeviceLink: true}); !errors.Is(err, ErrDecrypt) && !errors.Is(err, ErrTooLarge) {
		t.Fatalf("connection opened as blob: %v", err)
	}
}

func TestDeviceLinkBlobs(t *testing.T) {
	var ps PairSecret
	copy(ps[:], counting(1, 32))
	k := DerivePairKeys(ps)
	now := time.Unix(1_800_000_000, 0)
	local := EndpointBlob{Candidates: []Candidate{{Addr: "192.168.1.10:41820", Source: SourceLocal}}, Timestamp: now, Counter: 1}
	revoked := EndpointBlob{Retired: RetiredRevoked, Candidates: []Candidate{}, Timestamp: now, Counter: 2}
	dev := BlobOptions{DeviceLink: true}
	// "local" candidates are valid for both kinds of link since the
	// same-network rule (contracts §13.3.1): sealed and opened either way,
	// raw too, with the candidate intact.
	for _, o := range []BlobOptions{{}, dev} {
		body, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, local, o)
		if err != nil {
			t.Fatalf("local sealed (client link %v): %v", o.DeviceLink, err)
		}
		pt, _ := marshalBlob(local)
		raw, _ := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), pt, MaxBlobSize)
		for _, b := range [][]byte{body, raw} {
			got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b, o)
			if err != nil || len(got.Candidates) != 1 || got.Candidates[0] != local.Candidates[0] {
				t.Errorf("local opened (client link %v): %+v %v", o.DeviceLink, got, err)
			}
		}
	}
	for name, b := range map[string]EndpointBlob{"revoked": revoked} {
		if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s sealed for a pairing: %v", name, err)
		}
		body, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b, dev)
		if err != nil {
			t.Fatalf("%s sealed for a client link: %v", name, err)
		}
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s opened for a pairing: %v", name, err)
		}
		got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body, dev)
		if err != nil || got.Counter != b.Counter || got.Retired != b.Retired {
			t.Errorf("%s opened for a client link: %+v %v", name, got, err)
		}
		// The pairing path refuses it even when sealed raw (the
		// validation is in Open, not only in Seal).
		pt, _ := marshalBlob(b)
		raw, _ := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), pt, MaxBlobSize)
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, raw); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s raw opened for a pairing: %v", name, err)
		}
	}
	// A local candidate still needs a valid IP address, for either kind
	// of link.
	bad := EndpointBlob{Candidates: []Candidate{{Addr: "server.example.org:41820", Source: SourceLocal}}, Timestamp: now, Counter: 1}
	for _, o := range []BlobOptions{{}, dev} {
		if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, bad, o); !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("named local candidate (client link %v): %v", o.DeviceLink, err)
		}
		pt, _ := marshalBlob(bad)
		raw, _ := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), pt, MaxBlobSize)
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, raw, o); !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("named local candidate opened (client link %v): %v", o.DeviceLink, err)
		}
	}
	// Revoked with candidates is invalid.
	rc := revoked
	rc.Candidates = local.Candidates
	if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, rc, dev); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("revoked with candidates: %v", err)
	}
}

// TestCodeErrorWords: the errors a person reads when a code is wrong say
// server and connection code (contracts §30).
func TestCodeErrorWords(t *testing.T) {
	for _, err := range []error{ErrNotDeviceCode, ErrInvalidDeviceCode, ErrOldDeviceCode, ErrIsInvite} {
		m := strings.ToLower(err.Error())
		for _, old := range []string{"device", "box", "enrol", "partner"} {
			if strings.Contains(m, old) {
				t.Errorf("%q says %q", err, old)
			}
		}
	}
}
