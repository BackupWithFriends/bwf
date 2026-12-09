package pairing

import (
	"errors"
	"strings"
	"testing"
)

func TestNewInviteRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		host string
		port uint16
		want string // HostPort
	}{
		{"backupwithfriends.com", 443, "backupwithfriends.com"},
		{"BackupWithFriends.COM.", 443, "backupwithfriends.com"},
		{"localhost", 8080, "localhost:8080"},
		{"127.0.0.1", 41821, "127.0.0.1:41821"},
		{"2001:DB8::1", 443, "[2001:db8::1]"},
		{"0:0:0:0:0:0:0:1", 8443, "[::1]:8443"},
	} {
		inv, err := NewInvite(tc.host, tc.port)
		if err != nil {
			t.Errorf("NewInvite(%q, %d): %v", tc.host, tc.port, err)
			continue
		}
		if inv.Secret.IsZero() {
			t.Errorf("NewInvite(%q): zero secret", tc.host)
		}
		if got := inv.HostPort(); got != tc.want {
			t.Errorf("NewInvite(%q).HostPort() = %q, want %q", tc.host, got, tc.want)
		}
		s := inv.SecretString()
		if s != strings.ToLower(s) {
			t.Errorf("SecretString is not lowercase: %q", s)
		}
		back, err := ParseInvite(s)
		if err != nil {
			t.Errorf("ParseInvite(SecretString) failed: %v", err)
			continue
		}
		if back != inv {
			t.Errorf("round trip changed the invite for %q", tc.host)
		}
	}
	for _, bad := range []string{"", "[::1]", "a..b", "-a.com", "1.2.3", "0.0.0.0", "::", "ff02::1", "fe80::1%eth0", "bücher.de"} {
		if _, err := NewInvite(bad, 443); err == nil {
			t.Errorf("NewInvite(%q) succeeded", bad)
		}
	}
	if _, err := NewInvite("example.com", 0); err == nil {
		t.Error("NewInvite with port 0 succeeded")
	}
}

func TestParseInviteLenient(t *testing.T) {
	want := Invite{Secret: vecInviteSecret(), Host: "backupwithfriends.com", Port: 443}
	for _, in := range []string{
		vecInvite,
		strings.ToUpper(vecInvite),
		"BwF1:AAAQEAYEAUDAOCAJBIFQYDIOB4@BackupWithFriends.com",
		"  bwf1:aaaqeayeaudaoc\najbifqydiob4@backupwith\r\nfriends.com \t",
		"\uFEFFbwf1:aaaq\u200Beayeaudaocajb\u200Cifqydiob4\u200D@backupwith\u2060friends.com",
		"bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com.",
		"bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com:443",
		"bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com\u00A0", // no-break space
	} {
		got, err := ParseInvite(in)
		if err != nil {
			t.Errorf("ParseInvite(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseInvite(%q) gave a different invite", in)
		}
		if got.SecretString() != vecInvite {
			t.Errorf("canonical form = %q", got.SecretString())
		}
	}
}

func TestParseInviteHosts(t *testing.T) {
	const sec = "bwf1:aaaqeayeaudaocajbifqydiob4@"
	for _, tc := range []struct {
		in, host string
		port     uint16
		out      string // canonical HostPort
	}{
		{"[2001:db8::1]", "2001:db8::1", 443, "[2001:db8::1]"},
		{"[2001:DB8:0:0::1]:8443", "2001:db8::1", 8443, "[2001:db8::1]:8443"},
		{"[::1]:443", "::1", 443, "[::1]"},
		{"192.0.2.1:1", "192.0.2.1", 1, "192.0.2.1:1"},
		{"192.0.2.1.:65535", "192.0.2.1", 65535, "192.0.2.1:65535"},
		{"localhost:8080", "localhost", 8080, "localhost:8080"},
		{"a-b.example:80", "a-b.example", 80, "a-b.example:80"},
	} {
		inv, err := ParseInvite(sec + tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if inv.Host != tc.host || inv.Port != tc.port || inv.HostPort() != tc.out {
			t.Errorf("%q: got host %q port %d hostport %q", tc.in, inv.Host, inv.Port, inv.HostPort())
		}
	}
}

func TestParseInviteErrors(t *testing.T) {
	const secretPart = "aaaqeayeaudaocajbifqydiob4"
	const sec = "bwf1:" + secretPart + "@"
	cases := []struct {
		in   string
		want error // ErrInvalidInvite, ErrNotInvite, or nil for *InviteVersionError
	}{
		{"", ErrNotInvite},
		{"hello", ErrNotInvite},
		{"bwf:" + secretPart + "@h", ErrNotInvite},
		{"bwf01:" + secretPart + "@h", ErrNotInvite},
		{"bwfx:" + secretPart + "@h", ErrNotInvite},
		{"bwf99999999999:" + secretPart + "@h", ErrNotInvite},
		{"https://backupwithfriends.com", ErrNotInvite},
		{"bwf1:" + secretPart, ErrInvalidInvite},
		{"bwf1:" + secretPart + "@", ErrInvalidInvite},
		{"bwf1:@host", ErrInvalidInvite},
		{"bwf1:" + secretPart[:25] + "@h.com", ErrInvalidInvite},
		{"bwf1:" + secretPart + "a@h.com", ErrInvalidInvite},
		{"bwf1:0aaqeayeaudaocajbifqydiob4@h.com", ErrInvalidInvite},
		{"bwf1:1aaqeayeaudaocajbifqydiob4@h.com", ErrInvalidInvite},
		{"bwf1:8aaqeayeaudaocajbifqydiob4@h.com", ErrInvalidInvite},
		{"bwf1:aaaqeayeaudaocajbifqydiob5@h.com", ErrInvalidInvite}, // non-canonical trailing bits
		{"bwf1:77777777777777777777777775@h.com", ErrInvalidInvite}, // §16 edge
		{"bwf1:aaaqeayeaudaocajbifqydiob=@h.com", ErrInvalidInvite},
		{"bwf1:aaaqeayeaudaocajbifqydioſ4@h.com", ErrInvalidInvite}, // long s maps to S
		{sec + "2001:db8::1", ErrInvalidInvite},
		{sec + "2001:db8::1:443", ErrInvalidInvite},
		{sec + "[2001:db8::1", ErrInvalidInvite},
		{sec + "[2001:db8::1]x", ErrInvalidInvite},
		{sec + "[fe80::1%eth0]", ErrInvalidInvite},
		{sec + "[192.0.2.1]", ErrInvalidInvite},
		{sec + "[::]", ErrInvalidInvite},
		{sec + "h.com:0", ErrInvalidInvite},
		{sec + "h.com:65536", ErrInvalidInvite},
		{sec + "h.com:0443", ErrInvalidInvite},
		{sec + "h.com:+443", ErrInvalidInvite},
		{sec + "h.com:", ErrInvalidInvite},
		{sec + "h.com:443444", ErrInvalidInvite},
		{sec + ":443", ErrInvalidInvite},
		{sec + "h_x.com", ErrInvalidInvite},
		{sec + "-h.com", ErrInvalidInvite},
		{sec + "h-.com", ErrInvalidInvite},
		{sec + "h..com", ErrInvalidInvite},
		{sec + "h.com..", ErrInvalidInvite},
		{sec + "1.2.3", ErrInvalidInvite},
		{sec + "01.2.3.4", ErrInvalidInvite},
		{sec + strings.Repeat("a", 64) + ".com", ErrInvalidInvite},
		{sec + strings.Repeat("a.", 127) + "com", ErrInvalidInvite}, // 257 characters
		{sec + "bücher.de", ErrInvalidInvite},
		{sec + "h.com/path", ErrInvalidInvite},
		{sec + "user@h.com", ErrInvalidInvite},
		{"bwf2:" + secretPart + "@h.com", nil},
		{"BWF2:" + secretPart + "@h.com", nil},
	}
	for _, tc := range cases {
		_, err := ParseInvite(tc.in)
		if err == nil {
			t.Errorf("ParseInvite(%q) succeeded", tc.in)
			continue
		}
		if tc.want == nil {
			var ve *InviteVersionError
			if !errors.As(err, &ve) || ve.Got != 2 {
				t.Errorf("ParseInvite(%q) = %v, want InviteVersionError{2}", tc.in, err)
			}
		} else if !errors.Is(err, tc.want) {
			t.Errorf("ParseInvite(%q) = %v, want %v", tc.in, err, tc.want)
		}
		// No error may contain the secret part, in any letter case.
		low := strings.ToLower(err.Error())
		if strings.Contains(low, secretPart) || strings.Contains(low, secretPart[:10]) || strings.Contains(low, "77777777") {
			t.Errorf("error for %q contains the secret: %v", tc.in, err)
		}
	}
}

func TestInviteVersionErrorMessage(t *testing.T) {
	e := &InviteVersionError{Got: 2}
	want := "this invite uses invite format 2, but this version of bwf understands format 1; update bwf on this server"
	if e.Error() != want {
		t.Errorf("got %q", e.Error())
	}
	if !strings.Contains((&InviteVersionError{Got: 0}).Error(), "the server that made the invite") {
		t.Error("format 0 should blame the inviting server")
	}
}

func TestBase32Edge(t *testing.T) {
	var s InviteSecret
	for i := range s {
		s[i] = 0xff
	}
	inv := Invite{Secret: s, Host: "h.com", Port: 443}
	if got := inv.SecretString(); got != "bwf1:77777777777777777777777774@h.com" {
		t.Errorf("all-0xff = %q", got)
	}
	if _, err := ParseInvite("bwf1:77777777777777777777777774@h.com"); err != nil {
		t.Errorf("canonical all-0xff rejected: %v", err)
	}
	for _, last := range "4567" {
		in := "bwf1:7777777777777777777777777" + string(last) + "@h.com"
		_, err := ParseInvite(in)
		if (err == nil) != (last == '4') {
			t.Errorf("%q: err = %v", in, err)
		}
	}
}
