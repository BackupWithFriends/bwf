package tray

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

const roleText = "bwfd: this data directory belongs to a server, not a client: /d holds 2 friends.\n  bwfd was started as a client (--mode client).\n  If this computer is that server, start bwfd without --mode client.\n"

// writer is a StartFunc whose child writes text to the log and then
// exits with the status the test sends.
type writer struct {
	recorder
	text string
}

func (w *writer) start(program string, args []string, log *os.File) (Process, error) {
	p, err := w.recorder.start(program, args, log)
	if err == nil {
		log.WriteString(w.text)
	}
	return p, err
}

func newWriterLauncher(t *testing.T, text string) (*Launcher, *writer, string) {
	t.Helper()
	exe, _ := install(t, true)
	data := filepath.Join(t.TempDir(), "data")
	w := &writer{text: text}
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: data, Start: w.start, GOOS: "linux"})
	return l, w, filepath.Join(data, "bwfd.log")
}

func exitWith(t *testing.T, l *Launcher, w *writer, now time.Time, status int) string {
	t.Helper()
	w.procs[len(w.procs)-1].status <- status
	return l.Exited(now, <-l.Exits())
}

func TestLauncherFatalStops(t *testing.T) {
	l, w, _ := newWriterLauncher(t, roleText)
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	l.Unreachable(t0)
	notice := exitWith(t, l, w, t0.Add(time.Second), 3)
	if !strings.HasPrefix(notice, "bwfd stopped (status 3)") {
		t.Errorf("notice %q", notice)
	}
	st := l.State()
	if !st.Fatal || !strings.HasPrefix(st.Failure, "this data directory belongs to a server, not a client") || st.Missing || st.LogPath == "" {
		t.Fatalf("state %+v", st)
	}
	for _, d := range []time.Duration{time.Minute, time.Hour, 24 * time.Hour} {
		l.Unreachable(t0.Add(d))
	}
	if w.count() != 1 {
		t.Fatalf("%d starts after status 3, want 1", w.count())
	}
	l.Release()
	if l.State().Fatal {
		t.Error("still fatal after Release")
	}
	l.Unreachable(t0.Add(25 * time.Hour))
	if w.count() != 2 {
		t.Errorf("%d starts after Release, want 2", w.count())
	}
}

// Another status keeps the back-off; the failure text shows.
func TestLauncherFailureOtherStatus(t *testing.T) {
	l, w, _ := newWriterLauncher(t, "bwfd: cannot open the socket\n")
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	l.Unreachable(t0)
	exitWith(t, l, w, t0.Add(time.Second), 1)
	if st := l.State(); st.Fatal || st.Failure != "cannot open the socket" {
		t.Fatalf("state %+v", st)
	}
	l.Unreachable(t0.Add(5 * time.Second))
	if w.count() != 1 {
		t.Error("started inside the back-off")
	}
	l.Unreachable(t0.Add(12 * time.Second))
	if w.count() != 2 {
		t.Error("not started after the back-off")
	}
}

func TestLauncherFailureCleared(t *testing.T) {
	l, w, _ := newWriterLauncher(t, "bwfd: boom\n")
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	l.Unreachable(t0)
	exitWith(t, l, w, t0.Add(time.Second), 3)
	l.Answered(t0.Add(time.Minute))
	if st := l.State(); st.Failure != "" || st.Fatal {
		t.Errorf("not cleared: %+v", st)
	}
}

// A log at the rotation size is renamed before the start: the offset is
// of the new file, so the failure in it is found.
func TestLauncherOffsetAfterRotate(t *testing.T) {
	l, w, logPath := newWriterLauncher(t, "bwfd: after the rotation\n")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(strings.Repeat("x", logRotateSize)), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	l.Unreachable(t0)
	exitWith(t, l, w, t0.Add(time.Second), 1)
	if got := l.State().Failure; got != "after the rotation" {
		t.Errorf("failure %q", got)
	}
}

func TestLauncherStateMissing(t *testing.T) {
	exe, _ := install(t, false)
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), GOOS: "linux"})
	if !l.State().Missing {
		t.Error("Missing is false")
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		err  error
		want Unreachable
	}{
		{&localapi.NotRunningError{SocketPath: "/s"}, NotRunning},
		{&localapi.PermissionError{SocketPath: "/s"}, NoPermission},
		{fmt.Errorf("talking to bwfd: %w", context.DeadlineExceeded), NotAnswering},
		{fmt.Errorf("x: %w", &net.DNSError{IsTimeout: true}), NotAnswering},
		{errors.New("EOF"), BadAnswer},
		{&localapi.APIError{Status: 500}, BadAnswer},
	} {
		if got := Classify(c.err); got != c.want {
			t.Errorf("Classify(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}

// TestStopItemNotAnswering: the item says "Stop bwf" whenever its detail
// line tells the user to choose it, and offersStop (what a click does)
// agrees with the title in every case.
func TestStopItemNotAnswering(t *testing.T) {
	nr := &localapi.NotRunningError{SocketPath: "/s"}
	st := &localapi.Status{Role: "device"}
	for _, c := range []struct {
		name string
		in   Input
		want string
	}{
		{"answers", Input{Status: st, Control: Control{Shown: true}}, titleStop},
		{"stuck, the launcher's child", Input{Err: context.DeadlineExceeded, Control: Control{Shown: true, CanEnd: true}}, titleStop},
		{"stuck, the unit's", Input{Err: context.DeadlineExceeded, Control: Control{Shown: true, ByUnit: true, CanEnd: true}}, titleStop},
		{"stuck, started some other way", Input{Err: context.DeadlineExceeded, Control: Control{Shown: true}}, titleStart},
		{"stuck after Stop bwf", Input{Err: context.DeadlineExceeded, Control: Control{Shown: true, CanEnd: true, Stopped: true}}, titleStart},
		{"not running", Input{Err: nr, Control: Control{Shown: true, CanEnd: true}}, titleStart},
		{"bad answer", Input{Err: errors.New("EOF"), Control: Control{Shown: true, CanEnd: true}}, titleStart},
	} {
		c.in.Now, c.in.Loc = now, zone
		m := Derive(c.in)
		it := m.Items[ItemStartStop]
		if !it.Visible || !it.Enabled || it.Title != c.want {
			t.Errorf("%s: item %+v, want %q", c.name, it, c.want)
		}
		if offersStop(c.in) != (c.want == titleStop) {
			t.Errorf("%s: offersStop = %v", c.name, !(c.want == titleStop))
		}
		if strings.Contains(m.Items[ItemDetail].Title, "choose Stop bwf") && it.Title != titleStop {
			t.Errorf("%s: the detail names Stop bwf, the item is %q", c.name, it.Title)
		}
	}
}

// TestDeriveUnreachable: one case per row 1a to 1i of contracts §28.1.4.
func TestDeriveUnreachable(t *testing.T) {
	nr := &localapi.NotRunningError{SocketPath: "/run/bwfd.sock"}
	long := "/" + strings.Repeat("d/", 100) + "bwfd.log"
	for _, c := range []struct {
		name         string
		in           Input
		head, detail string
		help         string
	}{
		{"1a", Input{Err: nr, Control: Control{Shown: true, Stopped: true}, LogHint: "Log: x"}, "bwf is stopped: no backups run", "", ""},
		{"1b", Input{Err: nr, Launch: LaunchState{Missing: true}, LogHint: "Log: /l"}, "bwf cannot start", "bwfd is not installed next to bwf-tray: install bwf again", "Log: /l"},
		{"1c", Input{Err: nr, Launch: LaunchState{Fatal: true, Failure: "belongs to a server"}, LogHint: "Log: /l"}, "bwf cannot start", "belongs to a server", "Log: /l"},
		{"1d", Input{Err: nr, Launch: LaunchState{Failure: "port in use"}, LogHint: "Log: /l"}, "bwfd stopped", "port in use", "Log: /l"},
		{"1e launcher", Input{Err: nr, Control: Control{Shown: true}, LogHint: "Log: /l"}, "bwfd is not running", "Starting it again…", "Log: /l"},
		{"1e unit", Input{Err: nr, Control: Control{Shown: true, ByUnit: true}, LogHint: "Log: journalctl --user -u bwfd"}, "bwfd is not running", "Choose Start bwf to start it", "Log: journalctl --user -u bwfd"},
		{"1f", Input{Err: nr, LogHint: "Details: run bwf doctor in a terminal"}, "bwfd is not running", "Start bwfd; this menu updates when it runs", "Details: run bwf doctor in a terminal"},
		{"1g", Input{Err: &localapi.PermissionError{SocketPath: "/s"}, LogHint: "Details: run bwf doctor in a terminal"}, "bwf may not use this bwfd", "Permission denied on its socket: run bwf doctor in a terminal", "Details: run bwf doctor in a terminal"},
		{"1h manages", Input{Err: context.DeadlineExceeded, Control: Control{Shown: true, CanEnd: true}, LogHint: "Log: /l"}, "bwfd runs but does not answer", "It may be busy or stuck: choose Stop bwf, then Start bwf", "Log: /l"},
		{"1h manages, not its own", Input{Err: context.DeadlineExceeded, Control: Control{Shown: true}, LogHint: "Log: /l"}, "bwfd runs but does not answer", "It may be stuck: end bwfd in Task Manager or Activity Monitor; bwf then starts it again", "Log: /l"},
		{"1h", Input{Err: context.DeadlineExceeded, LogHint: "Log: /l"}, "bwfd runs but does not answer", "It may be busy or stuck: restart bwfd", "Log: /l"},
		{"1i", Input{Err: errors.New("talking to bwfd:\n EOF"), LogHint: "Log: /l"}, "bwfd does not answer", "talking to bwfd: EOF", "Log: /l"},
		{"long hint", Input{Err: nr, LogHint: "Log: " + long}, "bwfd is not running", "Start bwfd; this menu updates when it runs", ""},
	} {
		c.in.Now, c.in.Loc = now, zone
		m := Derive(c.in)
		if m.Items[ItemHeadline].Title != c.head {
			t.Errorf("%s: headline %q, want %q", c.name, m.Items[ItemHeadline].Title, c.head)
		}
		d := m.Items[ItemDetail]
		if c.detail == "" && d.Visible || c.detail != "" && (!d.Visible || d.Enabled || d.Title != c.detail) {
			t.Errorf("%s: detail %+v, want %q", c.name, d, c.detail)
		}
		h := m.Items[ItemHelp]
		switch {
		case c.name == "long hint":
			if !strings.HasPrefix(h.Title, "…") || len([]rune(h.Title)) != 120 || !strings.HasSuffix(h.Title, "bwfd.log") || !h.Visible {
				t.Errorf("long hint: %q", h.Title)
			}
		case c.help == "" && h.Visible, c.help != "" && (!h.Visible || h.Title != c.help):
			t.Errorf("%s: help %+v, want %q", c.name, h, c.help)
		}
		for _, id := range []ItemID{ItemLast, ItemNext, ItemConn, ItemWarnings} {
			if m.Items[id].Visible {
				t.Errorf("%s: item %d is shown", c.name, id)
			}
		}
		if want := map[bool]icons.State{true: icons.Warning, false: icons.Error}[c.name == "1a"]; m.Icon != want {
			t.Errorf("%s: icon %v, want %v", c.name, m.Icon, want)
		}
	}
}

// TestItemOrder pins the menu's order (contracts §28.0.1) as far as the
// built slices go; each later slice updates it.
func TestItemOrder(t *testing.T) {
	want := []ItemID{ItemHeadline, ItemDetail, ItemLast, ItemNext, ItemConn, ItemWarnings, ItemHelp, ItemNotice,
		ItemConnect, ItemFolders, ItemBackupNow, ItemPause, ItemRestore, ItemOpen, ItemStartStop, ItemNotify, ItemAutostart, ItemQuit}
	for i, id := range want {
		if int(id) != i {
			t.Errorf("item %d has id %d", i, id)
		}
	}
	// ItemConnect is the first item after the first separator.
	for id := ItemID(0); id < NumItems; id++ {
		if id.SeparatorBefore() {
			if id != ItemConnect {
				t.Errorf("the first separator is before item %d, not ItemConnect", id)
			}
			break
		}
	}
	if NumItems != ItemID(len(want)) || NumItems != 18 {
		t.Errorf("NumItems = %d, want %d", NumItems, len(want))
	}
	for id := ItemID(0); id < NumItems; id++ {
		if id.IsLabel() != (id <= ItemNotice) || id.IsCheckbox() != (id == ItemNotify || id == ItemAutostart) ||
			id.SeparatorBefore() != (id == ItemConnect || id == ItemNotify) {
			t.Errorf("item %d: label %v checkbox %v separator %v", id, id.IsLabel(), id.IsCheckbox(), id.SeparatorBefore())
		}
	}
}

// fakeJournal is what journalctl prints for a failed unit whose bwfd
// wrote lines: only those with "-t bwfd", else also the user manager's
// own lines about the unit, which come after them.
func fakeJournal(lines string, args []string) string {
	if slices.Contains(args, "-t") && slices.Contains(args, "bwfd") {
		return lines
	}
	return "Started bwfd.service - Backup With Friends on this computer.\n" + lines +
		"bwfd.service: Main process exited, code=exited, status=3/NOTIMPLEMENTED\n" +
		"bwfd.service: Failed with result 'exit-code'.\n"
}

// TestUnitFailure: the unit's failure from systemd and the journal, with
// a fake command runner.
func TestUnitFailure(t *testing.T) {
	var ran [][]string
	show := "ActiveState=failed\nExecMainStatus=3\n"
	journal := roleText
	u := &SystemdUserUnit{Name: "bwfd.service",
		run: func(_ context.Context, args ...string) ([]byte, error) {
			ran = append(ran, append([]string{"systemctl"}, args...))
			return []byte(show), nil
		},
		journal: func(_ context.Context, args ...string) ([]byte, error) {
			ran = append(ran, append([]string{"journalctl"}, args...))
			return []byte(fakeJournal(journal, args)), nil
		}}
	f, err := u.Failure(context.Background())
	if err != nil || !f.Fatal || !strings.HasPrefix(f.Text, "this data directory belongs to a server, not a client") {
		t.Fatalf("%+v %v", f, err)
	}
	if got := strings.Join(ran[0], " "); got != "systemctl show bwfd.service --property=ActiveState,ExecMainStatus" {
		t.Errorf("show: %s", got)
	}
	if got := strings.Join(ran[1], " "); got != "journalctl -u bwfd.service -t bwfd -n 50 -o cat --no-pager" {
		t.Errorf("journal: %s", got)
	}
	// Not failed: no journal, nothing to say. Another status: not fatal.
	ran = nil
	show = "ActiveState=inactive\nExecMainStatus=0\n"
	if f, _ := u.Failure(context.Background()); f != (UnitFailure{}) || len(ran) != 1 {
		t.Errorf("inactive: %+v, %d commands", f, len(ran))
	}
	show, journal = "ActiveState=failed\nExecMainStatus=1\n", "bwfd: port in use\n"
	if f, _ := u.Failure(context.Background()); f.Fatal || f.Text != "port in use" {
		t.Errorf("status 1: %+v", f)
	}
	// systemctl failing is an error and no text.
	u.run = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no user manager") }
	if _, err := u.Failure(context.Background()); err == nil {
		t.Error("systemctl error was swallowed")
	}
}
