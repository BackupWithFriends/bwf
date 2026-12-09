package tray

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// The tray's items for device users (contracts §28.4).

// pageItems are the three items of §28.4.1.
var pageItems = []ItemID{ItemConnect, ItemFolders, ItemRestore}

// TestDeriveDeviceItems: one case per row of the table of §28.4.1.
func TestDeriveDeviceItems(t *testing.T) {
	nr := &localapi.NotRunningError{SocketPath: "/run/bwfd.sock"}
	withLink := func(state string, sources ...string) *localapi.Status {
		st := devStatus()
		st.Device.Link.State = state
		st.Device.Link.BoxName = "Home\n‮Box"
		st.Device.Sources = sources
		return st
	}
	box := &localapi.Status{Role: "box"}
	type want struct {
		title   string
		enabled bool
	} // title "" is hidden
	for _, c := range []struct {
		name string
		in   Input
		want [3]want // Connect, Folders, Restore
	}{
		{"unreachable client", Input{Err: nr, Role: roleDevice},
			[3]want{{}, {}, {titleRestore, false}}},
		{"stopped client", Input{Err: nr, Role: roleDevice, Control: Control{Shown: true, Stopped: true}},
			[3]want{{}, {}, {titleRestore, false}}},
		{"not connected", Input{Status: withLink("none"), Role: roleDevice},
			[3]want{{"Connect to a server…", true}, {}, {}}},
		{"no link state (older daemon)", Input{Status: withLink(""), Role: roleDevice},
			[3]want{{"Connect to a server…", true}, {}, {}}},
		{"confirm needed", Input{Status: withLink("confirm_needed"), Role: roleDevice},
			[3]want{{"Connecting to Home Box…", true}, {}, {}}},
		{"waiting for the server", Input{Status: withLink("waiting_box"), Role: roleDevice},
			[3]want{{"Connecting to Home Box…", true}, {}, {}}},
		{"active, no folders", Input{Status: withLink("active"), Role: roleDevice},
			[3]want{{}, {"Choose folders…", true}, {"Restore files…", true}}},
		{"active, folders", Input{Status: withLink("active", "/home/u/Documents"), Role: roleDevice},
			[3]want{{}, {}, {"Restore files…", true}}},
		{"revoked", Input{Status: withLink("revoked"), Role: roleDevice},
			[3]want{{}, {}, {}}},
		{"box", Input{Status: box, Role: "box"}, [3]want{{}, {}, {}}},
		{"server unreachable", Input{Err: nr, Role: "box"}, [3]want{{}, {}, {}}},
		{"no role yet", Input{Err: nr}, [3]want{{}, {}, {}}},
	} {
		c.in.Now, c.in.Loc = now, zone
		m := Derive(c.in)
		for i, id := range pageItems {
			it, w := m.Items[id], c.want[i]
			switch {
			case w.title == "" && it.Visible:
				t.Errorf("%s: item %d shown: %q", c.name, id, it.Title)
			case w.title != "" && (!it.Visible || it.Title != w.title || it.Enabled != w.enabled):
				t.Errorf("%s: item %d = %+v, want %q enabled %v", c.name, id, it, w.title, w.enabled)
			}
		}
		if c.name == "not connected" {
			// "Connect to a box…" is the first action of the menu.
			for id := ItemNotice + 1; id < ItemConnect; id++ {
				if m.Items[id].Visible {
					t.Errorf("item %d shows before Connect to a server…", id)
				}
			}
		}
	}
	// A long box name is cut, and the title still ends with "…".
	st := withLink("waiting_box")
	st.Device.Link.BoxName = strings.Repeat("b", 80)
	got := Derive(Input{Status: st, Role: roleDevice, Now: now, Loc: zone}).Items[ItemConnect].Title
	if !strings.HasPrefix(got, "Connecting to bbb") || !strings.HasSuffix(got, "b…") || len([]rune(got)) != len("Connecting to ")+maxName {
		t.Errorf("long name: %q", got)
	}
}

// signinLinkAPI is a device whose bwfd mints sign-in links; status is
// the device's status.
func signinLinkAPI(t *testing.T, st *localapi.Status) *localapitest.Server {
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, st)
	api.Set("GET /v1/web", 200, localapi.WebStatus{Enabled: true, PasswordSet: true, Scheme: "http", Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}})
	api.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: testLink, ExpiresAt: now.Add(time.Minute)})
	return api
}

const testLink = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"

// signinBodies are the bodies of the sign-in link calls.
func signinBodies(api *localapitest.Server) []string {
	var out []string
	for _, c := range api.Calls() {
		if c.Path == "/v1/web/signin-link" {
			out = append(out, strings.TrimSpace(c.Body))
		}
	}
	return out
}

// TestOpenPageNext: each item sends its row's page as next, and opens
// the link (contracts §28.4.2).
func TestOpenPageNext(t *testing.T) {
	for _, c := range []struct {
		link    string
		sources []string
		id      ItemID
		next    string
	}{
		{"none", nil, ItemConnect, "/welcome"},
		{"confirm_needed", nil, ItemConnect, "/welcome/connect"},
		{"waiting_box", nil, ItemConnect, "/welcome/connect"},
		{"active", nil, ItemFolders, "/welcome/folders"},
		{"active", nil, ItemRestore, "/snapshots"},
		{"active", []string{"/d"}, ItemRestore, "/snapshots"},
	} {
		st := devStatus()
		st.Device.Link.State, st.Device.Sources = c.link, c.sources
		api := signinLinkAPI(t, st)
		h := start(t, api)
		h.click(c.id)
		bodies := signinBodies(api)
		if len(bodies) != 1 || bodies[0] != `{"next":"`+c.next+`"}` {
			t.Errorf("%s item %d: sent %v, want next %s", c.link, c.id, bodies, c.next)
		}
		if len(h.opened) != 1 || h.opened[0] != testLink || h.notice() != "Opening bwf in your browser." {
			t.Errorf("%s item %d: opened %d, notice %q", c.link, c.id, len(h.opened), h.notice())
		}
		m := h.be.last()
		for _, s := range []string{h.logs.String(), m.Tooltip, m.Items[ItemNotice].Title} {
			if strings.Contains(s, "SECRET") || strings.Contains(s, "token=") {
				t.Errorf("the link leaked: %q", s)
			}
		}
		if !strings.Contains(h.logs.String(), "item="+map[ItemID]string{ItemConnect: "connect", ItemFolders: `"choose folders"`, ItemRestore: "restore"}[c.id]) {
			t.Errorf("the action is not logged:\n%s", h.logs)
		}
	}
}

// TestOpenPageOlderDaemon: a daemon that refuses next (400) is asked
// again with {}; its link is opened.
func TestOpenPageOlderDaemon(t *testing.T) {
	api := signinLinkAPI(t, devStatus())
	api.Handle("POST /v1/web/signin-link", func(w http.ResponseWriter, _ *http.Request, body []byte) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "next") {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"` + localapi.CodeBadRequest + `","message":"unknown field \"next\""}`))
			return
		}
		w.Write([]byte(`{"url":"` + testLink + `","expires_at":"2025-12-03T15:05:00+02:00"}`))
	})
	h := start(t, api)
	h.click(ItemRestore)
	if b := signinBodies(api); len(b) != 2 || b[0] != `{"next":"/snapshots"}` || b[1] != "{}" {
		t.Errorf("bodies %v", b)
	}
	if len(h.opened) != 1 || h.opened[0] != testLink || h.notice() != "Opening bwf in your browser." {
		t.Errorf("opened %d, notice %q", len(h.opened), h.notice())
	}
}

// TestOpenPageFallback: no link for a UI off loopback (web_not_local):
// the plain address followed by the page.
func TestOpenPageFallback(t *testing.T) {
	api := signinLinkAPI(t, devStatus())
	api.SetError("POST /v1/web/signin-link", 409, localapi.CodeWebNotLocal, "x")
	h := start(t, api)
	h.click(ItemFolders)
	if len(h.opened) != 1 || h.opened[0] != "http://127.0.0.1:8420/welcome/folders" || h.notice() != "Sign in with your password." {
		t.Errorf("opened %v, notice %q", h.opened, h.notice())
	}
	h.opened = nil
	h.click(ItemRestore)
	if len(h.opened) != 1 || h.opened[0] != "http://127.0.0.1:8420/snapshots" {
		t.Errorf("opened %v", h.opened)
	}
}

// TestHiddenItemIgnored: a click on a hidden or disabled page item sends
// nothing (§26.6).
func TestHiddenItemIgnored(t *testing.T) {
	st := devStatus()
	st.Device.Sources = []string{"/d"}
	api := signinLinkAPI(t, st)
	h := start(t, api)
	d := 5 * time.Second
	for _, id := range []ItemID{ItemConnect, ItemFolders} { // enrolled, with folders: hidden
		d = h.clickIgnored(id, d)
	}
	rev := devStatus()
	rev.Device.Link.State = "revoked"
	api.Set("GET /v1/status", 200, rev)
	d = h.tick(d)
	for _, id := range pageItems { // revoked: all hidden
		d = h.clickIgnored(id, d)
	}
	api.Down() // unreachable: Restore files… shown, disabled
	d = h.tick(d)
	if it := h.be.last().Items[ItemRestore]; !it.Visible || it.Enabled {
		t.Fatalf("Restore files… while bwfd is down: %+v", it)
	}
	for _, id := range pageItems {
		d = h.clickIgnored(id, d)
	}
	if len(h.opened) != 0 {
		t.Errorf("opened %v", h.opened)
	}
}
