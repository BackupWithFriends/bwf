package tray

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// Wednesday 3 December 2025, 15:04, in a zone east of UTC so that the
// day boundary is not UTC's.
var (
	zone = time.FixedZone("test", 2*3600)
	now  = time.Date(2025, 12, 3, 15, 4, 0, 0, zone)
)

func TestWhen(t *testing.T) {
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{now.Add(-time.Hour), "today at 14:04"},
		{time.Date(2025, 12, 3, 0, 1, 0, 0, zone), "today at 00:01"},
		{time.Date(2025, 12, 2, 23, 59, 0, 0, zone), "yesterday at 23:59"},
		{time.Date(2025, 12, 4, 9, 0, 0, 0, zone), "tomorrow at 09:00"},
		{time.Date(2025, 11, 27, 8, 0, 0, 0, zone), "on Thursday at 08:00"},
		{time.Date(2025, 12, 9, 8, 0, 0, 0, zone), "on Tuesday at 08:00"},
		{time.Date(2025, 11, 26, 8, 0, 0, 0, zone), "on 26 Nov at 08:00"},
		{time.Date(2025, 12, 10, 8, 0, 0, 0, zone), "on 10 Dec at 08:00"},
		{time.Date(2024, 12, 3, 8, 0, 0, 0, zone), "on 3 Dec 2024"},
		// The same instant in UTC is still read in the given zone.
		{time.Date(2025, 12, 2, 22, 30, 0, 0, time.UTC), "today at 00:30"},
	} {
		if got := when(c.t, now, zone); got != c.want {
			t.Errorf("when(%v) = %q, want %q", c.t, got, c.want)
		}
	}
}

func TestClean(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Bob's\nNAS\t\tbox", "Bob's NAS box"},
		{"  lead and trail  ", "lead and trail"},
		{"a\x00b\x1bc\x7fd\u0085e", "abcde"},
		{"evil\u202egnp.exe", "evilgnp.exe"},
		{"x\u2066y\u2069z\u200f", "xyz"},
		{"line\u2028sep\u2029par", "linesep" + "par"},
		{"bad\xffutf8", "badutf8"},
	} {
		if got := clean(c.in, 60); got != c.want {
			t.Errorf("clean(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("é", 70)
	got := clean(long, 60)
	if utf8.RuneCountInString(got) != 60 || !strings.HasSuffix(got, "…") {
		t.Errorf("cut: %q (%d runes)", got, utf8.RuneCountInString(got))
	}
	if got := clean(strings.Repeat("a", 60), 60); got != strings.Repeat("a", 60) {
		t.Error("60 runes were cut")
	}
}

// devStatus is an enrolled, connected, idle device that backed up an
// hour ago.
func devStatus() *localapi.Status {
	return &localapi.Status{Role: "device", Device: &localapi.DeviceSelf{
		Link:     localapi.DeviceEnrolment{State: "active", BoxName: "Home\nBox"},
		Box:      localapi.DeviceBox{Connection: "connected"},
		Run:      localapi.DeviceRunInfo{State: "idle", LastSuccessAt: now.Add(-time.Hour), NextRunAt: now.Add(time.Hour)},
		Warnings: []localapi.Warning{},
	}}
}

func derive(st *localapi.Status, mut func(*localapi.DeviceSelf)) Model {
	if mut != nil {
		mut(st.Device)
	}
	return Derive(Input{Status: st, Role: st.Role, Now: now, Loc: zone})
}

// shown lists the visible items' titles, for messages.
func shown(m Model) map[ItemID]string {
	out := map[ItemID]string{}
	for i, it := range m.Items {
		if it.Visible {
			out[ItemID(i)] = it.Title
		}
	}
	return out
}

func TestDeriveDeviceRows(t *testing.T) {
	warn := []localapi.Warning{{Message: "Folder /x is missing"}}
	for _, c := range []struct {
		name string
		mut  func(*localapi.DeviceSelf)
		icon icons.State
		head string
	}{
		{"2 none", func(d *localapi.DeviceSelf) { d.Link.State = "none"; d.Run.LastError = "x" }, icons.Error, "Not connected to a server yet"},
		{"2 empty", func(d *localapi.DeviceSelf) { d.Link.State = "" }, icons.Error, "Not connected to a server yet"},
		{"3 revoked", func(d *localapi.DeviceSelf) { d.Link.State = "revoked"; d.Run.State = "running" }, icons.Error, "Removed from Home Box"},
		{"4 confirm", func(d *localapi.DeviceSelf) { d.Link.State = "confirm_needed"; d.Run.State = "running" }, icons.Busy, "Connecting to Home Box"},
		{"4 waiting_box", func(d *localapi.DeviceSelf) { d.Link.State = "waiting_box"; d.Link.BoxName = "" }, icons.Busy, "Connecting to your server"},
		{"4 awaiting confirm", func(d *localapi.DeviceSelf) {
			d.Warnings = []localapi.Warning{{Code: "box_confirm", Message: "Waiting for Home Box to confirm this computer."}}
			d.Run.LastError = "x"
		}, icons.Warning, "Waiting for Home Box to confirm this computer"},
		{"5 running", func(d *localapi.DeviceSelf) { d.Run.State = "running"; d.Run.LastError = "x"; d.Paused = true }, icons.Busy, "Backing up now"},
		{"6 unavailable", func(d *localapi.DeviceSelf) { d.Run.State = "unavailable"; d.Run.LastError = "restic\nmissing" }, icons.Error, "Cannot back up: restic missing"},
		{"7 failed", func(d *localapi.DeviceSelf) { d.Run.LastError = "x"; d.Paused = true }, icons.Error, "Last backup failed"},
		{"8 paused", func(d *localapi.DeviceSelf) { d.Paused = true; d.Warnings = warn }, icons.Warning, "Backups paused"},
		{"9 one warning", func(d *localapi.DeviceSelf) { d.Warnings = warn; d.Run.State = "waiting" }, icons.Warning, "1 warning"},
		{"9 warnings", func(d *localapi.DeviceSelf) { d.Warnings = append(warn, warn...) }, icons.Warning, "2 warnings"},
		{"10 waiting", func(d *localapi.DeviceSelf) { d.Run.State = "waiting"; d.Run.LastSuccessAt = time.Time{} }, icons.OK, "Waiting for Home Box"},
		{"11 no backup", func(d *localapi.DeviceSelf) { d.Run.LastSuccessAt = time.Time{} }, icons.OK, "No backup yet"},
		{"12 up to date", nil, icons.OK, "Backups are up to date"},
	} {
		m := derive(devStatus(), c.mut)
		if m.Icon != c.icon || m.Items[ItemHeadline].Title != c.head {
			t.Errorf("%s: %v %q", c.name, m.Icon, m.Items[ItemHeadline].Title)
		}
	}
	// Row 1: not running / does not answer; the lines hidden.
	for _, c := range []struct {
		err  error
		head string
	}{
		{&localapi.NotRunningError{SocketPath: "/x"}, "bwfd is not running"},
		{errors.New("talking to bwfd: timeout"), "bwfd does not answer"},
	} {
		m := Derive(Input{Err: c.err, Role: "device", Now: now, Loc: zone})
		sh := shown(m)
		if m.Icon != icons.Error || m.Items[ItemHeadline].Title != c.head || m.Tooltip != "bwf: "+c.head {
			t.Errorf("row 1: %v %q %q", m.Icon, m.Items[ItemHeadline].Title, m.Tooltip)
		}
		for _, id := range []ItemID{ItemLast, ItemNext, ItemConn, ItemWarnings} {
			if _, ok := sh[id]; ok {
				t.Errorf("row 1 shows item %d", id)
			}
		}
		if m.Items[ItemOpen].Enabled || m.Items[ItemBackupNow].Enabled || !m.Items[ItemBackupNow].Visible || !m.Items[ItemQuit].Enabled {
			t.Errorf("row 1 items: %+v", m.Items)
		}
	}
	// Rows 2 and 3 show the headline and the warnings line only.
	for _, st := range []string{"none", "revoked"} {
		sh := shown(derive(devStatus(), func(d *localapi.DeviceSelf) { d.Link.State = st }))
		for _, id := range []ItemID{ItemLast, ItemNext, ItemConn} {
			if _, ok := sh[id]; ok {
				t.Errorf("%s shows item %d", st, id)
			}
		}
		if sh[ItemWarnings] != "No warnings" {
			t.Errorf("%s: warnings line %q", st, sh[ItemWarnings])
		}
	}
}

func TestDeriveDeviceLines(t *testing.T) {
	m := derive(devStatus(), nil)
	sh := shown(m)
	if sh[ItemLast] != "Last backup: today at 14:04" || sh[ItemNext] != "Next backup: today at 16:04" ||
		sh[ItemConn] != "Home Box: connected" || sh[ItemWarnings] != "No warnings" {
		t.Errorf("lines: %v", sh)
	}
	if m.Tooltip != "bwf: Backups are up to date; last backup today at 14:04; next today at 16:04" {
		t.Errorf("tooltip %q", m.Tooltip)
	}
	if !m.Items[ItemBackupNow].Enabled || m.Items[ItemPause].Title != "Pause backups" || !m.Items[ItemPause].Enabled ||
		!m.Items[ItemOpen].Enabled || m.Items[ItemOpen].Title != "Open bwf" || m.Items[ItemQuit].Title != "Quit tray" ||
		m.Items[ItemAutostart].Title != "Start at login" || m.Items[ItemNotice].Visible {
		t.Errorf("items: %+v", m.Items)
	}
	for _, c := range []struct {
		name string
		mut  func(*localapi.DeviceSelf)
		id   ItemID
		want string // "" hidden
	}{
		{"never", func(d *localapi.DeviceSelf) { d.Run.LastSuccessAt = time.Time{} }, ItemLast, "Last backup: never"},
		{"paused", func(d *localapi.DeviceSelf) { d.Paused = true }, ItemNext, "Next backup: paused (Back up now still works)"},
		{"waiting", func(d *localapi.DeviceSelf) { d.Run.State = "waiting" }, ItemNext, "Next backup: when Home Box is reachable"},
		{"no next", func(d *localapi.DeviceSelf) { d.Run.NextRunAt = time.Time{} }, ItemNext, ""},
		{"connecting", func(d *localapi.DeviceSelf) { d.Box.Connection = "connecting" }, ItemConn, "Home Box: connecting"},
		{"disconnected", func(d *localapi.DeviceSelf) { d.Box.Connection = "disconnected" }, ItemConn, "Home Box: not connected"},
		{"last seen", func(d *localapi.DeviceSelf) {
			d.Box.Connection = "disconnected"
			d.Box.LastSeenAt = now.Add(-24 * time.Hour)
		}, ItemConn, "Home Box: not connected (last seen yesterday at 15:04)"},
		{"one warning", func(d *localapi.DeviceSelf) {
			d.Warnings = []localapi.Warning{{Message: "Friend \u202eevil\nname is full"}}
		}, ItemWarnings, "Warning: Friend evil name is full"},
		{"warnings", func(d *localapi.DeviceSelf) { d.Warnings = make([]localapi.Warning, 3) }, ItemWarnings, "3 warnings: open bwf to see them"},
	} {
		sh := shown(derive(devStatus(), c.mut))
		if sh[c.id] != c.want {
			t.Errorf("%s: %q, want %q", c.name, sh[c.id], c.want)
		}
	}
	// Enabling rules.
	for _, c := range []struct {
		name          string
		mut           func(*localapi.DeviceSelf)
		backup, pause bool
		pauseTitle    string
	}{
		{"running", func(d *localapi.DeviceSelf) { d.Run.State = "running" }, false, true, "Pause backups"},
		{"paused", func(d *localapi.DeviceSelf) { d.Paused = true }, true, true, "Resume backups"},
		{"confirm", func(d *localapi.DeviceSelf) { d.Link.State = "confirm_needed" }, false, false, "Pause backups"},
		{"revoked", func(d *localapi.DeviceSelf) { d.Link.State = "revoked" }, false, false, "Pause backups"},
	} {
		m := derive(devStatus(), c.mut)
		if m.Items[ItemBackupNow].Enabled != c.backup || m.Items[ItemPause].Enabled != c.pause || m.Items[ItemPause].Title != c.pauseTitle ||
			!m.Items[ItemBackupNow].Visible || !m.Items[ItemPause].Visible {
			t.Errorf("%s: %+v %+v", c.name, m.Items[ItemBackupNow], m.Items[ItemPause])
		}
	}
	// Notice and autostart.
	m = Derive(Input{Status: devStatus(), Role: "device", Now: now, Loc: zone, Notice: "Backup\nstarted.", Autostart: true})
	if m.Items[ItemNotice] != (Item{Title: "Backup started.", Visible: true}) || !m.Items[ItemAutostart].Checked {
		t.Errorf("notice %+v autostart %+v", m.Items[ItemNotice], m.Items[ItemAutostart])
	}
}

func TestTooltipCut(t *testing.T) {
	st := devStatus()
	st.Device.Run.State = "unavailable"
	st.Device.Run.LastError = strings.Repeat("x", 200)
	m := derive(st, nil)
	if n := utf8.RuneCountInString(m.Tooltip); n != 120 || !strings.HasSuffix(m.Tooltip, "…") {
		t.Errorf("tooltip of %d runes: %q", n, m.Tooltip)
	}
	if n := utf8.RuneCountInString(m.Items[ItemHeadline].Title); n != len("Cannot back up: ")+60 {
		t.Errorf("headline of %d runes", n)
	}
}

// boxStatus is a box with two sets, one friend active and connected,
// one active and not, and one unpaired.
func boxStatus() *localapi.Status {
	return &localapi.Status{Role: "box",
		Partners: []localapi.Partner{
			{Name: "Alice", Status: localapi.StatusActive, Connection: "connected"},
			{Name: "Carol", Status: localapi.StatusActive, Connection: "disconnected"},
			{Name: "Dave", Status: localapi.StatusUnpaired, Connection: "connected"},
		},
		Sets: []localapi.Set{
			{Label: "Photos", Source: "box", Run: localapi.SetRun{State: "idle", LastSuccessAt: now.Add(-2 * time.Hour), NextRunAt: now.Add(3 * time.Hour)}},
			{Label: "Docs", Run: localapi.SetRun{State: "idle", LastSuccessAt: now.Add(-3 * time.Hour), NextRunAt: now.Add(2 * time.Hour)}},
			// A device's set counts for warnings only.
			{Label: "Client", Source: "device", Run: localapi.SetRun{State: "running", LastError: "x", LastSuccessAt: now, NextRunAt: now.Add(time.Minute)}},
		},
	}
}

func deriveBoxWith(st *localapi.Status, al *localapi.AlertList) Model {
	return Derive(Input{Status: st, Alerts: al, Role: "box", Now: now, Loc: zone})
}

func TestDeriveBox(t *testing.T) {
	none := &localapi.AlertList{}
	one := &localapi.AlertList{Active: []localapi.Alert{{Message: "Alice has\nnot backed up"}}}
	two := &localapi.AlertList{Active: make([]localapi.Alert, 2)}
	for _, c := range []struct {
		name  string
		mut   func(*localapi.Status)
		al    *localapi.AlertList
		icon  icons.State
		head  string
		warns string
	}{
		{"7 ok", nil, none, icons.OK, "Backups are up to date", "No warnings"},
		{"2 backup", func(s *localapi.Status) {
			s.Sets[0].Run.State = "running"
			s.Sets[1].Run.State = "running"
			s.Sets[1].Run.Operation = "backup"
		}, none, icons.Busy, "Backing up now (Docs)", "No warnings"},
		{"2 other", func(s *localapi.Status) {
			s.Sets[1].Run.State = "running"
			s.Sets[1].Run.Operation = "prune"
			s.Sets[0].Run.LastError = "x"
		}, none, icons.Busy, "Working on Docs (prune)", "No warnings"},
		{"3 one", func(s *localapi.Status) { s.Sets[0].Run.State = "unavailable" }, two, icons.Error, "Backup of Photos failed", "2 alerts, 0 warnings: open bwf to see them"},
		{"3 more", func(s *localapi.Status) {
			s.Sets[0].Run.LastError = "x"
			s.Sets[1].Run.LastError = "y"
		}, none, icons.Error, "Backup of Docs failed and 1 more", "No warnings"},
		{"4 alert", func(s *localapi.Status) { s.Warnings = make([]localapi.Warning, 1) }, one, icons.Warning, "1 alert", "1 alert, 1 warning: open bwf to see them"},
		{"4 alert alone", nil, one, icons.Warning, "1 alert", "Alert: Alice has not backed up"},
		{"5 warnings", func(s *localapi.Status) {
			s.Warnings = make([]localapi.Warning, 1)
			s.Sets[2].Warnings = make([]localapi.Warning, 1)
			s.Partners[2].Warnings = make([]localapi.Warning, 1)
			s.Devices = []localapi.Device{{Warnings: make([]localapi.Warning, 1)}}
		}, none, icons.Warning, "4 warnings", "4 warnings: open bwf to see them"},
		{"5 unknown alerts", func(s *localapi.Status) {
			s.Warnings = []localapi.Warning{{Message: "restic is missing"}}
		}, nil, icons.Warning, "1 warning", "Warning: restic is missing (alerts unknown)"},
		{"6 no sets", func(s *localapi.Status) { s.Sets = s.Sets[2:] }, nil, icons.OK, "No backup sets on this server", "No warnings (alerts unknown)"},
	} {
		st := boxStatus()
		if c.mut != nil {
			c.mut(st)
		}
		m := deriveBoxWith(st, c.al)
		if m.Icon != c.icon || m.Items[ItemHeadline].Title != c.head || m.Items[ItemWarnings].Title != c.warns {
			t.Errorf("%s: %v %q %q", c.name, m.Icon, m.Items[ItemHeadline].Title, m.Items[ItemWarnings].Title)
		}
		if m.Items[ItemBackupNow].Visible || m.Items[ItemPause].Visible || !m.Items[ItemOpen].Enabled {
			t.Errorf("%s: run or pause shown on a server", c.name)
		}
	}
	// Lines: the box sets only; the earliest next of the unpaused ones.
	st := boxStatus()
	sh := shown(deriveBoxWith(st, none))
	if sh[ItemLast] != "Last backup: today at 13:04" || sh[ItemNext] != "Next backup: today at 17:04" || sh[ItemConn] != "Friends: 1 of 2 connected" {
		t.Errorf("server lines %v", sh)
	}
	st.Sets[1].Paused = true
	st.Partners = st.Partners[2:]
	sh = shown(deriveBoxWith(st, none))
	if sh[ItemNext] != "Next backup: today at 18:04" || sh[ItemConn] != "" {
		t.Errorf("paused set / no active friend: %v", sh)
	}
	st.Sets[0].Paused = true
	st.Sets[0].Run.LastSuccessAt = time.Time{}
	st.Sets[1].Run.LastSuccessAt = time.Time{}
	sh = shown(deriveBoxWith(st, none))
	if sh[ItemNext] != "" || sh[ItemLast] != "Last backup: never" {
		t.Errorf("all paused, never: %v", sh)
	}
	// An older daemon: no role is a box.
	st = boxStatus()
	st.Role = ""
	if m := Derive(Input{Status: st, Alerts: none, Now: now, Loc: zone}); m.Items[ItemHeadline].Title != "Backups are up to date" || m.Items[ItemBackupNow].Visible {
		t.Errorf("no role: %+v", m.Items)
	}
}

// TestModelComparable: Model is compared with == by the loop.
func TestModelComparable(t *testing.T) {
	a := derive(devStatus(), nil)
	b := derive(devStatus(), nil)
	if a != b {
		t.Error("the same input gives different models")
	}
	b.Items[ItemNotice].Visible = true
	if a == b {
		t.Error("different models compare equal")
	}
}

// TestWhenZero: a time that was never set reads "never" (contracts §28.1.1).
func TestWhenZero(t *testing.T) {
	if got := when(time.Time{}, now, zone); got != "never" {
		t.Errorf("when(zero) = %q", got)
	}
}

// TestPagesAreLinkDestinations: every page the tray opens is a destination
// a sign-in link accepts (contracts §28.2.1), and the connect page is the
// renamed one.
func TestPagesAreLinkDestinations(t *testing.T) {
	for _, p := range []string{pageWelcome, pageConnect, pageFolders, pageRestore} {
		if !localapi.ValidLinkNext(p) {
			t.Errorf("%q is not a valid link destination", p)
		}
	}
	if pageConnect != "/welcome/connect" {
		t.Errorf("pageConnect = %q", pageConnect)
	}
}
