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

	"github.com/bwf/bwf/internal/tunnel"
)

// Known answers of contracts §24.19.4. If the implementation disagrees,
// the contract says to stop and report rather than change the vectors.
const (
	vecEnrolRoot    = "d521b14dd86ed02805f3bee3d48cce842221eba785fa2f056fa33bd17daf0254"
	vecEnrolMailbox = "16ec50d341736179db319be733550e021509b94bc8e5c696dc0ee8a75400fa54"
	vecEnrolKey     = "b9f1b17b2d3c175395c26090f87adda03224bc75095f9863879cc3e3178e37f2"
	vecZZRoot       = "18bf0a655e05a62118c9bdc81a5329d7cf59b6454c4bb7c736c495bdbd6b8ea8"
	vecEnrolShareA  = "675dd574ed7789310b3d2e7681f3790b466c773b1521fecf36577958371ea52f"
	vecEnrolShareB  = "605a725d2a4adfeeb1a29e17edd621c1b7593ee8cdbc44ac6c4ab6e2f805d23c"
	vecDevSecret    = "0cac9036aa7b5609e6210b98af2517d52b0fd1eb17a1a42adff6e8de30b9775a"
	vecDevPairID    = "7b2615789e115f368e5c9c0ca999e097574581814b85239253a0e635a9b6a941"
	vecDevEPAB      = "58bdffd3781a426add00301a50454e59ee01ce5c4bbb7fead6fd41d717f91615"
	vecDevEPBA      = "40e92654a86894651d0737eedf55ea647c593840adf5c66695aec9eb049fd10b"
	vecDevPSK       = "4be194c40d57d6a769a5a842b4edf1ea73044886ca633ea7223137b81b93ec57"
	vecPairContrast = "3a4161116446ac40e4da1442f2547babc9ca387cb4800aa7b18927318aaaa51b"
)

// lightKDF keeps the other tests fast; only the vector test pays the real
// 64 MiB Argon2id.
var lightKDF = EnrolKDFParams{Time: 1, MemoryKiB: 64, Threads: 1}

func mustCode(t *testing.T, s string) EnrolCode {
	t.Helper()
	c, _, _, err := ParseEnrolCode(s)
	if err != nil {
		t.Fatalf("ParseEnrolCode: %v", err)
	}
	return c
}

func TestEnrolVectors(t *testing.T) {
	for _, typed := range []string{"k7qpm-x2rta", "K7QPM X2RTA", "k7qpm-x2rta@rv.backupwithfriends.com"} {
		c := mustCode(t, typed)
		if c.SecretString() != "k7qpmx2rta" {
			t.Fatalf("canonical of %q = %q", typed, c.SecretString())
		}
	}
	c := mustCode(t, "k7qpm-x2rta")
	root := StretchEnrolCode(c, DefaultEnrolKDF)
	if got := hex.EncodeToString(root[:]); got != vecEnrolRoot {
		t.Fatalf("enrolment root %s, want %s", got, vecEnrolRoot)
	}
	mb, key := DeriveEnrolKeys(root)
	if mb.Hex() != vecEnrolMailbox {
		t.Fatalf("mailbox_id %s", mb.Hex())
	}
	if got := hex.EncodeToString(key[:]); got != vecEnrolKey {
		t.Fatalf("enrol_key %s", got)
	}
	// The independent HKDF reference (the info strings are spelt out here).
	if got := refHKDF(t, root[:], "bwf-enrol-mailbox-id-v1", 32); !bytes.Equal(got, mb[:]) {
		t.Fatal("mailbox info string differs from the contract")
	}
	if got := refHKDF(t, root[:], "bwf-enrol-key-v1", 32); !bytes.Equal(got, key[:]) {
		t.Fatal("enrol key info string differs from the contract")
	}
	ad := enrolAD(mb, SlotA)
	wantAD := mustHex(t, "6277662d656e726f6c2d6d7367"+"00"+"01"+"61"+vecEnrolMailbox)
	if len(ad) != 48 || !bytes.Equal(ad, wantAD) {
		t.Fatalf("ad %x", ad)
	}
	zz := StretchEnrolCode(mustCode(t, "00000000zz"), DefaultEnrolKDF)
	if got := hex.EncodeToString(zz[:]); got != vecZZRoot {
		t.Fatalf("root of 00000000zz %s", got)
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
		t.Fatalf("device secret %x / %x", dsA[:], dsB[:])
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
		t.Fatal("device secret equals the pair secret")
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

func TestParseEnrolCode(t *testing.T) {
	ok := []struct {
		in, code, host string
		port           uint16
	}{
		{"k7qpm-x2rta", "k7qpmx2rta", "", 0},
		{"  K7QPM\tX2RTA \n", "k7qpmx2rta", "", 0},
		{"k7qpm\u200bx2rta", "k7qpmx2rta", "", 0},
		{"k7qpm\ufeff-x2rta", "k7qpmx2rta", "", 0},
		{"I1Lo0-abcde", "11100abcde", "", 0},
		{"k7qpm-x2rta@rv.example.org", "k7qpmx2rta", "rv.example.org", 443},
		{"k7qpm-x2rta@RV.Example.org:8443", "k7qpmx2rta", "rv.example.org", 8443},
		{"k7qpm-x2rta@[2001:db8::1]:8443", "k7qpmx2rta", "2001:db8::1", 8443},
		{"k7qpm-x2rta@[2001:db8::1]", "k7qpmx2rta", "2001:db8::1", 443},
		{"k7qpm-x2rta@127.0.0.1:9000", "k7qpmx2rta", "127.0.0.1", 9000},
	}
	for _, c := range ok {
		code, host, port, err := ParseEnrolCode(c.in)
		if err != nil || code.SecretString() != c.code || host != c.host || port != c.port {
			t.Errorf("ParseEnrolCode(%q) = %q %q %d %v", c.in, code.SecretString(), host, port, err)
		}
	}
	bad := []string{
		"", "k7qpm-x2rt", "k7qpm-x2rtaa", "k7qpm-x2rtu", "k7qpm_x2rta", "k7qpm-x2rt\u00e9",
		"k7qpm-x2rta@", "k7qpm-x2rta@bad_host", "k7qpm-x2rta@2001:db8::1", "k7qpm-x2rta@host:0",
		"k7qpm-x2rta@host:99999",
	}
	for _, in := range bad {
		_, _, _, err := ParseEnrolCode(in)
		if !errors.Is(err, ErrNotEnrolCode) {
			t.Errorf("ParseEnrolCode(%q) = %v, want ErrNotEnrolCode", in, err)
			continue
		}
		code := strings.ReplaceAll(strings.SplitN(in, "@", 2)[0], "-", "")
		if code != "" && strings.Contains(err.Error(), code) {
			t.Errorf("error for %q contains the input: %v", in, err)
		}
		if strings.Contains(err.Error(), "bad_host") || strings.Contains(err.Error(), "99999") {
			t.Errorf("error for %q contains the host: %v", in, err)
		}
	}
	for _, in := range []string{"bwf1:abc@host", "BWF1:XYZ@rv.example.org", " bwf1:x"} {
		if _, _, _, err := ParseEnrolCode(in); !errors.Is(err, ErrIsInvite) {
			t.Errorf("ParseEnrolCode(%q) = %v, want ErrIsInvite", in, err)
		}
	}
	// A device code is not an invite on the box side either.
	if _, err := ParseInvite("k7qpm-x2rta"); !errors.Is(err, ErrNotInvite) {
		t.Fatalf("ParseInvite(device code) = %v", err)
	}
}

func TestEnrolCodeRoundTrip(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		c, err := NewEnrolCode()
		if err != nil {
			t.Fatal(err)
		}
		for _, hp := range []struct {
			h string
			p uint16
		}{{"", 0}, {DefaultRendezvousHost, 443}, {"rv.example.org", 443}, {"rv.example.org", 8443}, {"2001:db8::1", 9000}} {
			d := c.Display(hp.h, hp.p)
			got, host, port, err := ParseEnrolCode(d)
			if err != nil || got != c {
				t.Fatalf("round trip of a code with %s: %v", hp.h, err)
			}
			wantHost, wantPort := hp.h, hp.p
			if hp.h == DefaultRendezvousHost && hp.p == 443 {
				wantHost, wantPort = "", 0
			}
			if host != wantHost || port != wantPort {
				t.Fatalf("host %q %d, want %q %d (display %s)", host, port, wantHost, wantPort, d)
			}
		}
		if !strings.Contains(c.Display("", 0), "-") || len(c.Display("", 0)) != 11 {
			t.Fatalf("display form %q", c.Display("", 0))
		}
		seen[c.SecretString()] = true
	}
	if len(seen) < 199 {
		t.Fatalf("codes repeat: %d distinct of 200", len(seen))
	}
}

func TestEnrolSecretsRedacted(t *testing.T) {
	c := mustCode(t, "k7qpm-x2rta")
	r := StretchEnrolCode(c, lightKDF)
	for _, v := range []any{c, r, &c, &r} {
		var buf bytes.Buffer
		l := slog.New(slog.NewTextHandler(&buf, nil))
		l.Info("x", "v", v)
		js, _ := json.Marshal(v)
		for _, out := range []string{fmt.Sprint(v), fmt.Sprintf("%v %+v %#v %s %x %q", v, v, v, v, v, v), buf.String(), string(js)} {
			if strings.Contains(out, "k7qpm") || strings.Contains(out, "x2rta") || strings.Contains(out, hex.EncodeToString(r[:4])) {
				t.Fatalf("secret leaked: %s", out)
			}
		}
	}
}

// enrolPair builds a box message (slot a) and a device message (slot b).
func enrolPair(t *testing.T) (EnrolMessage, EnrolMessage) {
	t.Helper()
	box := tunnelKey(t)
	dev := tunnelKey(t)
	sa, _ := NewSecretShare()
	sb, _ := NewSecretShare()
	a := EnrolMessage{Role: EnrolRoleBox, PublicKey: box, DisplayName: "Box A", DeviceName: "Laptop A",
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
	mb, key := DeriveEnrolKeys(StretchEnrolCode(mustCode(t, "k7qpm-x2rta"), lightKDF))
	a, b := enrolPair(t)
	bodyA, err := SealEnrolMessage(key, mb, SlotA, a)
	if err != nil {
		t.Fatal(err)
	}
	gotA, err := OpenEnrolMessage(key, mb, SlotA, bodyA)
	if err != nil || gotA.DeviceName != "Laptop A" || gotA.DisplayName != "Box A" || gotA.PublicKey != a.PublicKey {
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
	other, okey := DeriveEnrolKeys(StretchEnrolCode(mustCode(t, "00000000zz"), lightKDF))
	if _, err := OpenEnrolMessage(okey, mb, SlotA, bodyA); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := OpenEnrolMessage(key, other, SlotA, bodyA); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong mailbox: %v", err)
	}
	// Fields per slot and role per slot.
	for name, mut := range map[string]func(*EnrolMessage, *EnrolMessage){
		"a role device":   func(a, b *EnrolMessage) { a.Role = EnrolRoleDevice },
		"b role box":      func(a, b *EnrolMessage) { b.Role = EnrolRoleBox },
		"a with os":       func(a, b *EnrolMessage) { a.OS = "linux" },
		"b with name":     func(a, b *EnrolMessage) { b.DeviceName = "x" },
		"b no os":         func(a, b *EnrolMessage) { b.OS = "" },
		"b bad arch":      func(a, b *EnrolMessage) { b.Arch = "AMD64" },
		"a no device":     func(a, b *EnrolMessage) { a.DeviceName = "" },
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
		"missing device":   `{"kind":"enrol","role":"box","wg_public_key":"%s","display_name":"B","proto_versions":[1],"key_share":"%s","software":"s"}`,
		"missing role":     `{"kind":"enrol","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s"}`,
		"role device in a": `{"kind":"enrol","role":"device","wg_public_key":"%s","display_name":"B","device_name":"L","proto_versions":[1],"key_share":"%s","software":"s"}`,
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
	mb, key := DeriveEnrolKeys(StretchEnrolCode(mustCode(t, "k7qpm-x2rta"), lightKDF))
	a, _ := enrolPair(t)
	enrolBody, err := SealEnrolMessage(key, mb, SlotA, a)
	if err != nil {
		t.Fatal(err)
	}
	pm := Message{Kind: KindPair, PublicKey: a.PublicKey, DisplayName: "Box A", ProtoVersions: []int{1},
		KeyShare: a.KeyShare, Software: "bwf/test"}
	pairBody, err := SealMessage(key, mb, SlotA, pm)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenMessage(key, mb, SlotA, enrolBody); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("enrolment opened as pairing: %v", err)
	}
	if _, err := OpenEnrolMessage(key, mb, SlotA, pairBody); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("pairing opened as enrolment: %v", err)
	}
	// Nor as an endpoint blob.
	if _, err := OpenEndpointBlob(EndpointKey(key), PairID(mb), SlotA, enrolBody, BlobOptions{DeviceLink: true}); !errors.Is(err, ErrDecrypt) && !errors.Is(err, ErrTooLarge) {
		t.Fatalf("enrolment opened as blob: %v", err)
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
			t.Fatalf("local sealed (device link %v): %v", o.DeviceLink, err)
		}
		pt, _ := marshalBlob(local)
		raw, _ := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), pt, MaxBlobSize)
		for _, b := range [][]byte{body, raw} {
			got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b, o)
			if err != nil || len(got.Candidates) != 1 || got.Candidates[0] != local.Candidates[0] {
				t.Errorf("local opened (device link %v): %+v %v", o.DeviceLink, got, err)
			}
		}
	}
	for name, b := range map[string]EndpointBlob{"revoked": revoked} {
		if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s sealed for a pairing: %v", name, err)
		}
		body, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, b, dev)
		if err != nil {
			t.Fatalf("%s sealed for a device link: %v", name, err)
		}
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s opened for a pairing: %v", name, err)
		}
		got, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, body, dev)
		if err != nil || got.Counter != b.Counter || got.Retired != b.Retired {
			t.Errorf("%s opened for a device link: %+v %v", name, got, err)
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
	bad := EndpointBlob{Candidates: []Candidate{{Addr: "box.example.org:41820", Source: SourceLocal}}, Timestamp: now, Counter: 1}
	for _, o := range []BlobOptions{{}, dev} {
		if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, bad, o); !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("named local candidate (device link %v): %v", o.DeviceLink, err)
		}
		pt, _ := marshalBlob(bad)
		raw, _ := sealRandom(k.SealKey(SlotA), blobAD(k.PairID, SlotA), pt, MaxBlobSize)
		if _, err := OpenEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, raw, o); !errors.Is(err, ErrInvalidMessage) {
			t.Fatalf("named local candidate opened (device link %v): %v", o.DeviceLink, err)
		}
	}
	// Revoked with candidates is invalid.
	rc := revoked
	rc.Candidates = local.Candidates
	if _, err := SealEndpointBlob(k.SealKey(SlotA), k.PairID, SlotA, rc, dev); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("revoked with candidates: %v", err)
	}
}
