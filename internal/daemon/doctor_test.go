package daemon

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// doctorChecks returns the checks of GET /v1/doctor by id (the first of
// an id) and the ids in order.
func doctorChecks(t *testing.T, b *testBox) (map[string]localapi.DoctorCheck, []string, localapi.Doctor) {
	t.Helper()
	doc, err := b.api.Doctor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]localapi.DoctorCheck{}
	var ids []string
	for _, c := range doc.Checks {
		if _, ok := by[c.ID]; !ok {
			by[c.ID] = c
		}
		ids = append(ids, c.ID)
	}
	return by, ids, doc
}

func wantStatus(t *testing.T, by map[string]localapi.DoctorCheck, id, status string) localapi.DoctorCheck {
	t.Helper()
	c, ok := by[id]
	if !ok {
		t.Fatalf("no %q check in %+v", id, by)
	}
	if c.Status != status {
		t.Errorf("%s: status %q (%q, fix %q), want %q", id, c.Status, c.Message, c.Fix, status)
	}
	return c
}

// goneDir makes a folder; the returned function removes it (sources must
// exist when they are chosen).
func goneDir(t *testing.T) (path string, remove func()) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p, func() {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
}

// plentyOfDisk makes the disk check independent of this host.
func plentyOfDisk(b *testBox) {
	b.d.doctorFree = func(string) (uint64, uint64, error) { return 100e9, 200e9, nil }
}

// TestDoctorDevice: a new device is todo for its link and folders and
// skips what needs a box; an enrolled one with folders and a backup is ok
// all through; a web server that cannot listen fails.
func TestDoctorDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logDir := t.TempDir()
	bin, gate := gatedRestic(t, logDir)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w := newEchoWorld(t)
	box := w.newBox("Home", func(c *Config) { deviceBoxConfig(c); c.ResticPath = bin })
	dev := w.newBox("laptop-d", func(c *Config) { deviceConfig(c); c.ResticPath = bin })
	plentyOfDisk(dev)

	// A new device.
	by, ids, doc := doctorChecks(t, dev)
	wantIDs := []string{"restic", "link", "box", "rendezvous", "folders", "last_backup", "web", "disk"}
	if !slices.Equal(ids, wantIDs) || doc.Role != "device" || doc.DataDir != dev.cfg.DataDir {
		t.Fatalf("new client: role %q, data %q, ids %v", doc.Role, doc.DataDir, ids)
	}
	if c := wantStatus(t, by, "restic", "ok"); !strings.Contains(c.Message, "restic 0.18.0") || !strings.Contains(c.Message, bin) {
		t.Errorf("restic message %q", c.Message)
	}
	if c := wantStatus(t, by, "link", "todo"); c.Message != "Not connected to a server yet" || !strings.Contains(c.Fix, "bwf connect CODE") {
		t.Errorf("link: %+v", c)
	}
	wantStatus(t, by, "box", "skip")
	wantStatus(t, by, "rendezvous", "skip")
	if c := wantStatus(t, by, "folders", "todo"); !strings.Contains(c.Fix, "bwf backup edit --suggested") {
		t.Errorf("folders fix: %q", c.Fix)
	}
	wantStatus(t, by, "last_backup", "skip")
	wantStatus(t, by, "web", "skip") // no web server in this test
	wantStatus(t, by, "disk", "ok")
	for _, c := range doc.Checks {
		if c.Status == "fail" {
			t.Errorf("a new client has a failing check: %+v", c)
		}
	}

	// Enrolled, with folders and a backup.
	enrolDevice(t, box, dev, "laptop-d")
	src := sourceDir(t, "doctor")
	if _, err := dev.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &[]string{src}}); err != nil {
		t.Fatal(err)
	}
	deviceBackup(t, dev, 0)
	waitFor(t, 30*time.Second, "the meeting point check is ok", func() bool {
		by, _, _ = doctorChecks(t, dev)
		return by["rendezvous"].Status == "ok"
	})
	for _, id := range []string{"restic", "link", "box", "rendezvous", "folders", "last_backup", "disk"} {
		wantStatus(t, by, id, "ok")
	}
	if c := by["link"]; c.Message != "Connected to Home" {
		t.Errorf("link: %q", c.Message)
	}
	if c := by["box"]; !strings.HasPrefix(c.Message, "Home is reachable over your local network at ") {
		t.Errorf("server: %q", c.Message)
	}
	if c := by["folders"]; c.Message != "1 folder, all present" {
		t.Errorf("folders: %q", c.Message)
	}
	if c := by["last_backup"]; c.Message != "Last backup" || c.At.IsZero() || time.Since(c.At) > time.Hour {
		t.Errorf("last_backup: %+v", c)
	}

	// A folder that is gone.
	gone, remove := goneDir(t)
	if _, err := dev.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &[]string{src, gone}}); err != nil {
		t.Fatal(err)
	}
	remove()
	by, _, _ = doctorChecks(t, dev)
	if c := wantStatus(t, by, "folders", "warn"); c.Message != "Missing: "+gone || !strings.Contains(c.Fix, "bwf backup edit --source") {
		t.Errorf("missing folder: %+v", c)
	}
}

// TestDoctorWebTaken: a web server whose address is taken fails the
// "web" check with the reason and the fix.
func TestDoctorWebTaken(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-w", func(c *Config) { deviceConfig(c); withWeb(ln.Addr().String())(c) })
	plentyOfDisk(dev)
	// "not listening yet" is a fail too, until the server has tried.
	waitFor(t, 20*time.Second, "the web server's failure", func() bool {
		by, _, _ := doctorChecks(t, dev)
		return by["web"].Status == "fail" && strings.HasPrefix(by["web"].Message, "The web pages are not listening: ")
	})
	by, _, _ := doctorChecks(t, dev)
	c := by["web"]
	if !strings.HasPrefix(c.Message, "The web pages are not listening: ") || !strings.Contains(c.Fix, "bwf settings --web-listen 127.0.0.1:PORT") {
		t.Errorf("web: %+v", c)
	}
}

// TestDoctorWebOK: a listening web server is ok, and the message has its
// address.
func TestDoctorWebOK(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-w", func(c *Config) { deviceConfig(c); withWeb("127.0.0.1:0")(c) })
	plentyOfDisk(dev)
	waitFor(t, 20*time.Second, "the web server listens", func() bool {
		by, _, _ := doctorChecks(t, dev)
		return by["web"].Status == "ok"
	})
	ws, err := dev.api.Web(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by, _, _ := doctorChecks(t, dev)
	c := wantStatus(t, by, "web", "ok")
	if want := localapi.WebPlainAddress(ws); want == "" || !strings.HasSuffix(c.Message, want) {
		t.Errorf("web message %q, want it to end with %q", c.Message, want)
	}
}

// TestDoctorDeviceBackupAge: the last backup check of a link that is
// active and has folders (the daemon's own clock and the box's alert days).
func TestDoctorDeviceBackupAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	d := &Daemon{now: func() time.Time { return now }}
	ds := localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: localapi.LinkActive}, Sources: []string{"/x"},
		Box: localapi.DeviceBox{Name: "Home"}}
	check := func(mod func(*localapi.DeviceSelf)) localapi.DoctorCheck {
		s := ds
		mod(&s)
		return d.doctorDeviceBackup(s)
	}
	if c := check(func(s *localapi.DeviceSelf) {}); c.Status != "todo" || c.Message != "No backup yet" || c.Fix != "bwf backup now" {
		t.Errorf("never: %+v", c)
	}
	if c := check(func(s *localapi.DeviceSelf) { s.Run.LastSuccessAt = now.Add(-time.Hour) }); c.Status != "ok" || c.At.IsZero() {
		t.Errorf("fresh: %+v", c)
	}
	c := check(func(s *localapi.DeviceSelf) { s.Run.LastSuccessAt = now.Add(-8 * 24 * time.Hour) })
	if c.Status != "warn" || c.Message != "No backup for more than 7 days" || !strings.Contains(c.Fix, "Check that Home is switched on") {
		t.Errorf("old: %+v", c)
	}
	d.dev.oldDays = 10
	if c := check(func(s *localapi.DeviceSelf) { s.Run.LastSuccessAt = now.Add(-8 * 24 * time.Hour) }); c.Status != "ok" {
		t.Errorf("old but within the server's days: %+v", c)
	}
	c = check(func(s *localapi.DeviceSelf) {
		s.Run.LastSuccessAt = now.Add(-time.Hour)
		s.Run.LastError = "restic: boom"
	})
	if c.Status != "fail" || c.Message != "The last backup failed: restic: boom" || !strings.Contains(c.Fix, "bwf backup now --wait") {
		t.Errorf("failed: %+v", c)
	}
	if c := check(func(s *localapi.DeviceSelf) { s.Sources = nil }); c.Status != "skip" {
		t.Errorf("no folders: %+v", c)
	}
	if c := check(func(s *localapi.DeviceSelf) { s.Link.State = localapi.LinkWaitingBox }); c.Status != "skip" {
		t.Errorf("no link: %+v", c)
	}
}

// TestDoctorDeviceBox: how and whether the box is reached, and when an
// unreachable box fails the check.
func TestDoctorDeviceBox(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	d := &Daemon{now: func() time.Time { return now }}
	ds := localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: localapi.LinkActive, CreatedAt: now.Add(-100 * 24 * time.Hour)},
		Box: localapi.DeviceBox{Name: "Home", Connection: localapi.BoxConnected, Endpoint: "203.0.113.7:41820"}}
	if c := d.doctorBox(ds); c.Status != "ok" || c.Message != "Home is reachable over the internet (direct connection) at 203.0.113.7:41820" {
		t.Errorf("internet: %+v", c)
	}
	ds.Box.Connection, ds.Box.LastError = localapi.BoxConnecting, "Home did not answer."
	ds.Box.LastSeenAt = now.Add(-time.Hour)
	c := d.doctorBox(ds)
	if c.Status != "warn" || c.Message != "Home is not reachable: Home did not answer" || !c.At.Equal(ds.Box.LastSeenAt) ||
		c.Fix != "Check that Home is switched on and online. bwf diagnose shows this computer's network." {
		t.Errorf("recent: %+v", c)
	}
	ds.Box.LastSeenAt = now.Add(-25 * time.Hour)
	if c := d.doctorBox(ds); c.Status != "fail" {
		t.Errorf("a day: %+v", c)
	}
	ds.Box.LastSeenAt = time.Time{}
	if c := d.doctorBox(ds); c.Status != "fail" || !c.ShowsTime() {
		t.Errorf("never seen, connected long ago: %+v", c)
	}
	ds.Link.CreatedAt = now.Add(-time.Minute)
	if c := d.doctorBox(ds); c.Status != "warn" {
		t.Errorf("never seen, just connected: %+v", c)
	}
	ds.Link.State = localapi.LinkWaitingBox
	if c := d.doctorBox(ds); c.Status != "skip" {
		t.Errorf("no link: %+v", c)
	}
}

// TestDoctorLink: each state of the link has its words and fix.
func TestDoctorLink(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	for _, tc := range []struct{ state, status, msg, fix string }{
		{localapi.LinkNone, "todo", "Not connected to a server yet", "bwf connect CODE"},
		{localapi.LinkConfirmNeeded, "todo", "Connecting to Home", "bwf connect --cancel"},
		{localapi.LinkWaitingBox, "todo", "Connecting to Home", "It connects as soon as Home is online"},
		{localapi.LinkActive, "ok", "Connected to Home", ""},
		{localapi.LinkRevoked, "fail", "Home removed this computer", "bwf connect --forget and bwf connect CODE"},
	} {
		c := d.doctorLink(localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: tc.state, BoxName: "Home"}})
		if c.Status != tc.status || !strings.Contains(c.Message, tc.msg) || !strings.Contains(c.Fix, tc.fix) {
			t.Errorf("%s: %+v", tc.state, c)
		}
	}
}

// TestDoctorBox: a box without friends or sets is todo; with a friend
// that is connected, a set whose folder is gone, and a failed set.
func TestDoctorBox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logDir := t.TempDir()
	bin := fakeRestic(t, logDir)
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) { fastConfig(c); c.ResticPath = bin })
	b := w.newBox("Bob", func(c *Config) { fastConfig(c); c.ResticPath = bin })
	plentyOfDisk(a)

	by, ids, doc := doctorChecks(t, a)
	if doc.Role != "box" || !slices.Equal(ids, []string{"restic", "friends", "rendezvous", "folders", "last_backup", "web", "disk"}) {
		t.Fatalf("new server: role %q, ids %v", doc.Role, ids)
	}
	wantStatus(t, by, "restic", "ok")
	if c := wantStatus(t, by, "friends", "todo"); c.Message != "No friends yet" || c.Fix != "bwf invite" {
		t.Errorf("friends: %+v", c)
	}
	if c := wantStatus(t, by, "folders", "todo"); c.Message != "No backup sets" || c.Fix != "bwf set create" {
		t.Errorf("folders: %+v", c)
	}
	wantStatus(t, by, "last_backup", "skip")
	wantStatus(t, by, "web", "skip")

	pairBoxes(t, a, b)
	waitFor(t, 30*time.Second, "the friend is connected", func() bool {
		by, _, _ = doctorChecks(t, a)
		return by["friends"].Status == "ok"
	})
	if c := by["friends"]; !strings.HasPrefix(c.Message, "Bob is reachable over your local network at 127.0.0.1:") {
		t.Errorf("friend: %+v", c)
	}

	src := t.TempDir()
	gone, remove := goneDir(t)
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Docs"), Sources: &[]string{src, gone}})
	if err != nil {
		t.Fatal(err)
	}
	remove()
	by, _, _ = doctorChecks(t, a)
	if c := wantStatus(t, by, "folders", "warn"); c.Message != "Missing: "+gone {
		t.Errorf("folders: %+v", c)
	}
	if c := wantStatus(t, by, "last_backup", "todo"); !strings.Contains(c.Message, "Docs") ||
		len(c.Fixes) != 1 || c.Fixes[0].Action != localapi.DoctorFixFirstBackup || c.Fixes[0].SetID != set.ID ||
		!strings.Contains(c.Fixes[0].Question, "Docs") {
		t.Errorf("last_backup: %+v", c)
	}
	// A backup that succeeds (only the existing source) is ok.
	if _, err := a.api.UpdateSet(ctx, set.ID, localapi.SetRequest{Sources: &[]string{src}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.RunSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	waitRun(t, a, set.ID, time.Time{})
	by, _, _ = doctorChecks(t, a)
	wantStatus(t, by, "folders", "ok")
	if c := wantStatus(t, by, "last_backup", "ok"); len(c.Fixes) != 0 {
		t.Errorf("a finished backup has fixes: %+v", c)
	}
}

// TestDoctorCopies (contracts §28.12): a copy to a friend whose last round
// failed is a "copies" warning that offers a retry; a copy that waits for
// the owner (the friend's box is full) is not offered one.
func TestDoctorCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logDir := t.TempDir()
	bin := fakeRestic(t, logDir)
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) { fastConfig(c); c.ResticPath = bin })
	b := w.newBox("Bob", func(c *Config) { fastConfig(c); c.ResticPath = bin })
	plentyOfDisk(a)
	pairBoxes(t, a, b)
	bob := a.onlyPartner().ID
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Docs"), Sources: &[]string{t.TempDir()}, Destinations: &[]string{bob}})
	if err != nil {
		t.Fatal(err)
	}
	_, ids, _ := doctorChecks(t, a)
	if slices.Contains(ids, "copies") {
		t.Errorf("a copies check without a stuck copy: %v", ids)
	}
	a.d.setMirrorState(set.ID, bob, localapi.MirrorQuotaFull, "full")
	if _, ids, _ = doctorChecks(t, a); slices.Contains(ids, "copies") {
		t.Errorf("a full friend is not a stuck copy: %v", ids)
	}
	a.d.setMirrorState(set.ID, bob, localapi.MirrorError, "no route to host")
	by, _, _ := doctorChecks(t, a)
	c := wantStatus(t, by, "copies", "warn")
	if !strings.Contains(c.Message, "The copy of Docs to Bob is stuck: no route to host") ||
		len(c.Fixes) != 1 || c.Fixes[0].Action != localapi.DoctorFixRetryCopy || c.Fixes[0].SetID != set.ID {
		t.Errorf("copies: %+v", c)
	}

	// The fix asks for a round now: the copy is marked for one, and no
	// backup is started.
	got, err := a.api.RetryCopy(ctx, set.ID)
	if err != nil || got.ID != set.ID {
		t.Fatalf("RetryCopy: %+v, %v", got, err)
	}
	ml := a.d.mirrorOf(set.ID, bob)
	a.d.runner.mu.Lock()
	dirty, state := ml.dirty, ml.state
	a.d.runner.mu.Unlock()
	if !dirty && state == localapi.MirrorError {
		t.Errorf("no round was asked for: dirty %v, state %s", dirty, state)
	}
	if st, _ := apiCode(errOf2(a.api.RetryCopy(ctx, "nothing"))); st != 404 {
		t.Errorf("unknown set: %d", st)
	}
}

func errOf2(_ localapi.Set, err error) error { return err }

// TestDoctorBoxBackupFailed: the worst set decides, and a failed one is
// a failure with its own label.
func TestDoctorBoxBackupFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bin := fakeRestic(t, t.TempDir())
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) { fastConfig(c); c.ResticPath = bin })
	plentyOfDisk(a)
	// The fake restic fails a source named "nosuchsource".
	bad := filepath.Join(t.TempDir(), "nosuchsource")
	if err := os.Mkdir(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Broken"), Sources: &[]string{bad}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.RunSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	waitRun(t, a, set.ID, time.Time{})
	by, _, _ := doctorChecks(t, a)
	c := wantStatus(t, by, "last_backup", "fail")
	if !strings.HasPrefix(c.Message, "The last backup of Broken failed: ") || !strings.Contains(c.Fix, `bwf set run "Broken"`) {
		t.Errorf("last_backup: %+v", c)
	}
}

// TestDoctorDeadline: a folder check that hangs is a warning, and the
// whole call answers within three seconds.
func TestDoctorDeadline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bin := fakeRestic(t, t.TempDir())
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) { fastConfig(c); c.ResticPath = bin })
	if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Docs"), Sources: &[]string{t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	a.d.doctorStat = func(string) error { <-release; return nil }
	a.d.doctorFree = func(string) (uint64, uint64, error) { <-release; return 0, 0, nil }
	start := time.Now()
	by, _, _ := doctorChecks(t, a)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("doctor took %v", took)
	}
	if c := wantStatus(t, by, "folders", "warn"); c.Message != "Could not check in time" {
		t.Errorf("folders: %+v", c)
	}
	if c := wantStatus(t, by, "disk", "warn"); c.Message != "Could not check in time" {
		t.Errorf("disk: %+v", c)
	}
}

// TestDoctorDisk: the thresholds of the disk check.
func TestDoctorDisk(t *testing.T) {
	t.Parallel()
	const GB = 1_000_000_000
	for _, tc := range []struct {
		free, total uint64
		status      string
	}{
		{100 * GB, 200 * GB, "ok"},
		{10 * GB, 1000 * GB, "warn"}, // under 5 % of the disk
		{4 * GB, 10 * GB, "warn"},    // under 5 GB
		{GB / 2, 10 * GB, "fail"},    // under 1 GB
		{6 * GB, 100 * GB, "ok"},
	} {
		c := localapi.DoctorDiskCheck("/data", tc.free, tc.total)
		if c.Status != tc.status || !strings.Contains(c.Message, "free on the disk of /data") {
			t.Errorf("free %d of %d: %+v, want %s", tc.free, tc.total, c, tc.status)
		}
	}
}

// TestHowReached: every class of address.
func TestHowReached(t *testing.T) {
	t.Parallel()
	const local, net = "your local network", "the internet (direct connection)"
	for ep, want := range map[string]string{
		"127.0.0.1:41820":        local,
		"[::1]:41820":            local,
		"10.1.2.3:41820":         local,
		"172.16.0.9:41820":       local,
		"172.32.0.9:41820":       net,
		"192.168.1.20:41820":     local,
		"169.254.3.4:41820":      local,
		"[fe80::1]:41820":        local,
		"[fd12:3456::1]:41820":   local,
		"[fc00::1]:41820":        local,
		"100.64.1.1:41820":       net, // carrier-grade NAT counts as the internet
		"203.0.113.7:41820":      net,
		"[2001:db8::7]:41820":    net,
		"[::ffff:192.168.1.5]:1": local,
		"not an address":         net,
	} {
		if got := howReached(ep, nil); got != want {
			t.Errorf("howReached(%q) = %q, want %q", ep, got, want)
		}
	}
	// A public address on one of this computer's networks is local; a
	// zero-length prefix never counts.
	onLink := []netip.Prefix{netip.MustParsePrefix("2001:db8:1:2::/64"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("::/0")}
	for ep, want := range map[string]string{
		"[2001:db8:1:2::9]:41820": local,
		"[2001:db8:1:3::9]:41820": net,
		"198.51.100.7:41820":      local,
		"203.0.113.7:41820":       net,
	} {
		if got := howReached(ep, onLink); got != want {
			t.Errorf("howReached(%q, onLink) = %q, want %q", ep, got, want)
		}
	}
}
