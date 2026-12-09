package main

// The invite link and the ready-to-send message (contracts §34).

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
	"github.com/backupwithfriends/bwf/internal/pairing"
)

const linkInvite = "bwf1:aaaqeayeaudaocajbifqydiob4@backupwithfriends.com"

func linkFake(t *testing.T) map[string]string {
	t.Helper()
	f := localapitest.New(t)
	f.Set("POST /v1/invites", 200, localapi.InviteInfo{ID: "i1", Invite: linkInvite, Kind: "pair", QuotaBytes: 500e9,
		ExpiresAt: time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC), State: localapi.InviteWaiting})
	return map[string]string{"BWF_SOCKET": f.Socket}
}

func checkMessage(t *testing.T, what, msg string) {
	t.Helper()
	for _, want := range []string{
		"keep an encrypted copy of each other's backups",
		"500 GB",
		"expires on 2026-12-10 ",
		"https://backupwithfriends.com/i#" + linkInvite,
		"bwf accept -): " + linkInvite,
		"six words",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("%s: no %q in %q", what, want, msg)
		}
	}
	if strings.Contains(strings.TrimSpace(msg), "\n") {
		t.Errorf("%s: not one paragraph: %q", what, msg)
	}
}

func TestInviteMessageText(t *testing.T) {
	chicago(t)
	env := linkFake(t)
	code, out, errs := runCLI(t, env, "", "invite", "--quota", "500G")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	// The raw invite comes first, on its own line (scripts read it).
	lines := strings.Split(out, "\n")
	if len(lines) < 3 || lines[2] != linkInvite {
		t.Errorf("the invite is not the first thing printed: %q", out)
	}
	if !strings.Contains(out, "\nhttps://backupwithfriends.com/i#"+linkInvite+"\n") {
		t.Errorf("no link on its own line: %q", out)
	}
	_, msg, ok := strings.Cut(out, "bwf invite --message prints only this):\n\n")
	if !ok {
		t.Fatalf("no message: %q", out)
	}
	checkMessage(t, "text", msg)
}

func TestInviteMessageOnly(t *testing.T) {
	env := linkFake(t)
	code, out, errs := runCLI(t, env, "", "invite", "--quota", "500G", "--message")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d %q %q", code, out, errs)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "Would you back up with me?") {
		t.Errorf("--message printed more than the message: %q", out)
	}
	checkMessage(t, "--message", out)
	for _, bad := range [][]string{
		{"invite", "--quota", "5G", "--message", "--json"},
		{"invite", "--quota", "5G", "--message", "--wait"},
		{"invite", "--message", "--cancel", "i1"},
	} {
		if code, _, _ := runCLI(t, env, "", bad...); code != 2 {
			t.Errorf("%v: exit %d, want 2", bad, code)
		}
	}
	// At a terminal, --message does not ask for the space: it needs --quota.
	withTerminal(t, true)
	if code, out, _ := runCLI(t, env, "", "invite", "--message"); code != 2 || out != "" {
		t.Errorf("--message without --quota: exit %d %q", code, out)
	}
}

func TestInviteJSONLinkAndMessage(t *testing.T) {
	env := linkFake(t)
	code, out, errs := runCLI(t, env, "", "invite", "--quota", "500G", "--json")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d %q", code, errs)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	// The earlier fields are still there (additive).
	if got["invite"] != linkInvite || got["id"] != "i1" || got["state"] != "waiting" || got["quota_bytes"] != 500e9 {
		t.Errorf("fields: %v", got)
	}
	if got["link"] != "https://backupwithfriends.com/i#"+linkInvite {
		t.Errorf("link: %v", got["link"])
	}
	msg, _ := got["message"].(string)
	checkMessage(t, "--json", msg)
}

// TestInviteLinkRoundTrip: the invite after the # comes back unchanged,
// and parses as the same invite, for every form of host.
func TestInviteLinkRoundTrip(t *testing.T) {
	for _, c := range []struct{ invite, link string }{
		{linkInvite, "https://backupwithfriends.com/i#" + linkInvite},
		{"bwf1:aaaqeayeaudaocajbifqydiob4@rv.example.org:8443", "https://backupwithfriends.com/i#bwf1:aaaqeayeaudaocajbifqydiob4@rv.example.org:8443"},
		{"bwf1:aaaqeayeaudaocajbifqydiob4@192.0.2.7:8421", "https://backupwithfriends.com/i#bwf1:aaaqeayeaudaocajbifqydiob4@192.0.2.7:8421"},
		{"bwf1:aaaqeayeaudaocajbifqydiob4@[2001:db8::1]:8443", "https://backupwithfriends.com/i#bwf1:aaaqeayeaudaocajbifqydiob4@%5B2001:db8::1%5D:8443"},
		{"bwf1:aaaqeayeaudaocajbifqydiob4@localhost", "https://backupwithfriends.com/i#bwf1:aaaqeayeaudaocajbifqydiob4@localhost"},
	} {
		link := localapi.InviteLink(c.invite)
		if link != c.link {
			t.Errorf("InviteLink(%q) = %q, want %q", c.invite, link, c.link)
		}
		back, ok := localapi.InviteFromLink(link)
		if !ok || back != c.invite {
			t.Errorf("InviteFromLink(%q) = %q %v", link, back, ok)
		}
		want, err := pairing.ParseInvite(c.invite)
		if err != nil {
			t.Fatalf("%s: %v", c.invite, err)
		}
		got, err := pairing.ParseInvite(back)
		if err != nil || got.SecretString() != want.SecretString() {
			t.Errorf("%s: parsed back as %v %v", c.invite, got, err)
		}
	}
	if _, ok := localapi.InviteFromLink("https://backupwithfriends.com/i"); ok {
		t.Error("a link without a fragment has an invite")
	}
}
