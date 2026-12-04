package tunnel

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
)

func TestKeyRoundTrip(t *testing.T) {
	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	if priv[0]&7 != 0 || priv[31]&0x80 != 0 || priv[31]&0x40 == 0 {
		t.Fatalf("private key not clamped: %x", priv[:])
	}

	parsed, err := ParsePrivateKey(priv.Base64Secret())
	if err != nil || parsed != priv {
		t.Fatalf("ParsePrivateKey round trip: %v", err)
	}

	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	parsedPSK, err := ParsePresharedKey(psk.Base64Secret())
	if err != nil || parsedPSK != psk {
		t.Fatalf("ParsePresharedKey round trip: %v", err)
	}

	pub := priv.PublicKey()
	parsedPub, err := ParsePublicKey(pub.String())
	if err != nil || parsedPub != pub {
		t.Fatalf("ParsePublicKey round trip: %v", err)
	}
	hexPub, err := parseHexPublicKey(pub.hex())
	if err != nil || hexPub != pub {
		t.Fatalf("parseHexPublicKey round trip: %v", err)
	}

	if _, err := ParsePublicKey("AAAA"); err == nil {
		t.Fatal("short key accepted")
	}
}

// TestPublicKeyVector checks X25519 against RFC 7748 §6.1 (Alice's keys).
func TestPublicKeyVector(t *testing.T) {
	priv, err := ParsePrivateKey("dwdtCnMYpX08FsFyUbJmRd9ML4frwJkqsXf7pR25LCo=")
	if err != nil {
		t.Fatal(err)
	}
	want := "hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo="
	if got := priv.PublicKey().String(); got != want {
		t.Fatalf("public key = %s, want %s", got, want)
	}
}

func TestDeriveAddress(t *testing.T) {
	var pub PublicKey
	for i := range pub {
		pub[i] = byte(i)
	}

	// Compute the expected value independently of DeriveAddress.
	sum := sha256.Sum256(append([]byte("bwf-addr-v1"), pub[:]...))
	var want [16]byte
	want[0] = 0xfd
	copy(want[1:], sum[:15])

	got := DeriveAddress(pub)
	if got != netip.AddrFrom16(want) {
		t.Fatalf("DeriveAddress = %v, want %v", got, netip.AddrFrom16(want))
	}
	if !got.Is6() || got.Is4In6() || got.As16()[0] != 0xfd {
		t.Fatalf("not a ULA address: %v", got)
	}
	if p := DerivePrefix(pub); p.Bits() != 128 || p.Addr() != got {
		t.Fatalf("DerivePrefix = %v", p)
	}
}

// TestSecretsRedacted checks plan §15.10 ("secrets never appear in logs")
// for the two secret key types: printing them, or a Config or PeerConfig
// that holds them, with any common fmt verb, slog handler or encoding/json
// never shows the key in base64, hex or decimal byte form.
func TestSecretsRedacted(t *testing.T) {
	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	// Forms a leaked secret could take. The decimal form is the start of
	// what %d or %v prints for a plain [32]byte.
	var forbidden []string
	for _, k := range [][]byte{priv[:], psk[:]} {
		forbidden = append(forbidden,
			base64.StdEncoding.EncodeToString(k),
			hex.EncodeToString(k),
			strings.Trim(fmt.Sprint(k[:8]), "[]"))
	}
	check := func(what, out string) {
		t.Helper()
		for _, f := range forbidden {
			if strings.Contains(out, f) {
				t.Errorf("%s leaks a secret: %s", what, out)
				return
			}
		}
	}

	values := map[string]any{
		"PrivateKey":   priv,
		"PresharedKey": psk,
		"Config":       Config{PrivateKey: priv, ListenPort: 1},
		"PeerConfig":   PeerConfig{PublicKey: priv.PublicKey(), PresharedKey: psk},
		"*PeerConfig":  &PeerConfig{PresharedKey: psk},
	}
	for name, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%d", "%q"} {
			check(name+" "+verb, fmt.Sprintf(verb, v))
		}
		check(name+" Sprint", fmt.Sprint(v))

		var text, js bytes.Buffer
		slog.New(slog.NewTextHandler(&text, nil)).Info("m", "v", v)
		check(name+" slog text", text.String())
		slog.New(slog.NewJSONHandler(&js, nil)).Info("m", "v", v)
		check(name+" slog JSON", js.String())

		// Config holds a *slog.Logger; JSON of it may fail, which is fine.
		if out, err := json.Marshal(v); err == nil {
			check(name+" json", string(out))
		}
	}
}
