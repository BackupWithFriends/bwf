package daemon

// Device mode in process (contracts §24.19.1): enrolment between a box and
// a device daemon over a real rendezvous and real tunnels, the device's
// backups through sessions, and the threat cases: a wrong code, a revoked
// device, deletes by the device, another device's set and sessions.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/tunnel"
)

// lightKDF keeps the code stretching fast in tests (both sides must use
// the same parameters).
var lightKDF = &pairing.EnrolKDFParams{Time: 1, MemoryKiB: 64, Threads: 1}

func deviceBoxConfig(c *Config) {
	fastConfig(c)
	// Liveness in seconds, so that a revoke is seen quickly.
	c.Timing.LivenessInterval = time.Second
	c.Timing.LivenessTimeout = time.Second
	c.EnrolKDF = lightKDF
}

// tokenRE matches a session URL's credentials (contracts §24.5.2).
var tokenRE = regexp.MustCompile(`bwf:[A-Za-z0-9_-]{43}`)

func deviceConfig(c *Config) {
	deviceBoxConfig(c)
	c.Mode = state.RoleDevice
}

// enrolDevice runs the whole enrolment of dev (named name) with box and
// waits until the link is active and the box sees the device connected.
func enrolDevice(t *testing.T, box, dev *testBox, name string) localapi.Device {
	t.Helper()
	ctx := context.Background()
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	de, err := dev.api.Enrol(ctx, en.Code)
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	if de.State != state.LinkConfirmNeeded || de.Words == "" || de.DeviceName != name {
		t.Fatalf("device enrolment = %+v", de)
	}
	var cand localapi.Enrolment
	waitFor(t, 20*time.Second, "the box sees the device's answer", func() bool {
		cand, err = box.api.Enrolment(ctx, en.ID)
		return err == nil && cand.State == localapi.EnrolConfirmNeeded
	})
	if cand.Words != de.Words {
		t.Fatalf("words differ: box %q, device %q", cand.Words, de.Words)
	}
	if cand.PublicKey != dev.status().Box.PublicKey {
		t.Fatalf("candidate key %s is not the device's", cand.PublicKey)
	}
	if _, err := dev.api.EnrolConfirm(ctx, de.BoxPublicKey); err != nil {
		t.Fatalf("device confirm: %v", err)
	}
	dv, err := box.api.ConfirmEnrolment(ctx, en.ID, cand.PublicKey)
	if err != nil {
		t.Fatalf("box confirm: %v", err)
	}
	waitFor(t, 30*time.Second, "the device link is active", func() bool {
		s, err := dev.api.EnrolStatus(ctx)
		return err == nil && s.State == state.LinkActive
	})
	waitFor(t, 30*time.Second, "the box sees the device connected", func() bool {
		v, err := box.api.Device(ctx, dv.ID)
		return err == nil && v.Connection == localapi.BoxConnected
	})
	return dv
}

// sourceDir makes a folder with a file to back up.
func sourceDir(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func needRestic(t *testing.T) {
	t.Helper()
	if os.Getenv("BWF_RESTIC") == "" {
		t.Skip("BWF_RESTIC is not set")
	}
}

// deviceBackup starts a backup now and waits for its history entry.
func deviceBackup(t *testing.T, dev *testBox, before int) localapi.DeviceRun {
	t.Helper()
	ctx := context.Background()
	if _, err := dev.api.DeviceRunNow(ctx); err != nil {
		t.Fatalf("run now: %v", err)
	}
	var h localapi.DeviceHistory
	waitFor(t, 90*time.Second, "the device's backup ends", func() bool {
		var err error
		h, err = dev.api.DeviceHistory(ctx)
		return err == nil && len(h.Runs) > before
	})
	return h.Runs[0]
}

func TestDeviceEnrolBackupRevoke(t *testing.T) {
	t.Parallel()
	needRestic(t)
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	var logs syncBuffer
	dev := w.newBox("laptop-a", func(c *Config) {
		deviceConfig(c)
		c.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	if s := dev.status(); s.Role != state.RoleDevice || s.Device == nil {
		t.Fatalf("device status role %q device %v", s.Role, s.Device)
	}
	// The other role's routes.
	if _, err := dev.api.Devices(ctx); !localapi.IsWrongRole(err) {
		t.Fatalf("devices on a device: %v", err)
	}
	if _, err := box.api.EnrolStatus(ctx); !localapi.IsWrongRole(err) {
		t.Fatalf("enrol on a box: %v", err)
	}

	dv := enrolDevice(t, box, dev, "laptop-a")
	set := dv.SetID
	// The device's last_seen_at follows its answered hellos while it stays
	// connected (not only the moment it connected).
	self1, err := dev.api.DeviceSelf(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "the device's last_seen_at to advance", func() bool {
		s, err := dev.api.DeviceSelf(ctx)
		return err == nil && s.Box.Connection == localapi.BoxConnected && s.Box.LastSeenAt.After(self1.Box.LastSeenAt)
	})
	// The device's liveness pings reach the box's device link (the box
	// uses them to tell a device that is still there from one that only
	// has a recent handshake, §24.5.1).
	waitFor(t, 15*time.Second, "the box to see the device's pings", func() bool {
		l := box.d.devLinkFor(dv.ID)
		return l != nil && l.controlFresh()
	})
	src := sourceDir(t, "first")
	if _, err := dev.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &[]string{src}}); err != nil {
		t.Fatal(err)
	}
	run := deviceBackup(t, dev, 0)
	if run.Result != state.RunResultOK || run.Snapshot == "" {
		t.Fatalf("first run = %+v", run)
	}
	var bs localapi.Set
	waitFor(t, 30*time.Second, "the box records the run", func() bool {
		var err error
		bs, err = box.api.Set(ctx, set)
		return err == nil && bs.Run.Snapshots == 1 && !bs.Run.LastSuccessAt.IsZero() && !bs.LastSnapshotArrivedAt.IsZero()
	})
	if bs.Source != state.SetSourceDevice || bs.Device != "laptop-a" || bs.Label != "laptop-a" {
		t.Fatalf("set view = %+v", bs)
	}
	// The device set's rules (§24.8.2).
	if _, err := box.api.UpdateSet(ctx, set, localapi.SetRequest{Sources: &[]string{"/tmp"}}); err == nil {
		t.Fatal("sources on a device set were accepted")
	}
	if _, err := box.api.UpdateSet(ctx, set, localapi.SetRequest{Label: ptr("other")}); err == nil {
		t.Fatal("a label on a device set with a device was accepted")
	}
	if _, err := box.api.RunSet(ctx, set); err == nil || !strings.Contains(err.Error(), "start a backup on that device") {
		t.Fatalf("run of a device set: %v", err)
	}
	if _, err := box.api.DeleteSet(ctx, set); err == nil || !strings.Contains(err.Error(), "revoke the device") {
		t.Fatalf("delete of a device set with a device: %v", err)
	}

	// The device's own view: snapshots and ls through a read session.
	snaps, err := dev.api.DeviceSnapshots(ctx)
	if err != nil || len(snaps.Snapshots) != 1 || snaps.Snapshots[0].ID != run.Snapshot {
		t.Fatalf("device snapshots = %+v, %v", snaps, err)
	}
	ls, err := dev.api.DeviceLs(ctx, run.Snapshot, src)
	if err != nil || len(ls.Entries) != 1 || ls.Entries[0].Name != "notes.txt" {
		t.Fatalf("ls = %+v, %v", ls, err)
	}

	// Threat: the device cannot delete or overwrite (append-only), even
	// with a valid backup session, and cannot reach another path.
	tryDeviceHTTP(t, dev, box, run.Snapshot)

	// A second backup appends: one new file and one changed file, which
	// the history counts on both sides (restic's summary, §24.9.2).
	if err := os.WriteFile(filepath.Join(src, "more.txt"), []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "notes.txt"), []byte("first, changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	run2 := deviceBackup(t, dev, 1)
	if run2.Result != state.RunResultOK || run2.FilesNew != 1 || run2.FilesChanged != 1 {
		t.Fatalf("second run = %+v, want 1 new and 1 changed file", run2)
	}
	waitFor(t, 30*time.Second, "the box records the second run with its counts", func() bool {
		v, err := box.api.Device(ctx, dv.ID)
		return err == nil && len(v.Runs) >= 2 && v.Runs[0].Snapshot == run2.Snapshot &&
			v.Runs[0].FilesNew == 1 && v.Runs[0].FilesChanged == 1
	})

	// Revoke: the device learns it, its sessions are refused.
	if _, err := box.api.RevokeDevice(ctx, dv.ID, "laptop-a"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	waitFor(t, 30*time.Second, "the device sees the revoke", func() bool {
		s, err := dev.api.EnrolStatus(ctx)
		return err == nil && s.State == state.LinkRevoked
	})
	bs, err = box.api.Set(ctx, set)
	if err != nil || bs.DeviceID != "" || bs.DeviceRevokedAt.IsZero() || bs.Run.Snapshots != 2 {
		t.Fatalf("set after revoke = %+v, %v", bs, err)
	}
	if _, err := dev.api.DeviceRunNow(ctx); err == nil {
		t.Fatal("a revoked device started a backup")
	}
	// The box no longer knows the device's key: a session request through
	// a tunnel it cannot complete fails.
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_, err = dev.d.control.DeviceSession(cctx, tunnel.DeriveAddress(mustKey(t, dv.PublicKey)), control.DeviceSessionRequest{Kind: control.DeviceSessionRead})
	cancel()
	if err == nil {
		t.Fatal("a revoked device opened a session")
	}
	// The session token never reached a log, an event or a run record.
	evs, _ := dev.api.Events(ctx)
	h, _ := dev.api.DeviceHistory(ctx)
	self, _ := dev.api.DeviceSelf(ctx)
	for what, text := range map[string]string{"log": logs.String(), "events": fmt.Sprint(evs), "history": fmt.Sprint(h), "status": fmt.Sprint(self)} {
		if m := tokenRE.FindString(text); m != "" {
			t.Errorf("a session token is in the device's %s", what)
		}
	}
	if !strings.Contains(logs.String(), "the box removed this device") {
		t.Error("the revoke was not logged")
	}
	// After the revoke the set is an ordinary set: it can be deleted.
	if _, err := box.api.DeleteSet(ctx, set); err != nil {
		t.Fatalf("delete after revoke: %v", err)
	}
}

func mustKey(t *testing.T, s string) tunnel.PublicKey {
	t.Helper()
	k, err := tunnel.ParsePublicKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// tryDeviceHTTP speaks HTTP from the device to the box's storage port
// through the tunnel, with a backup session open: DELETE of a snapshot,
// a re-upload of an existing one, a key upload and a config write are
// refused; nothing else is listening for the device (8001 refuses a
// device from the partner side only through the control routes).
func tryDeviceHTTP(t *testing.T, dev, box *testBox, snapshot string) {
	t.Helper()
	ctx := context.Background()
	boxAddr := tunnel.DeriveAddress(box.d.ownPub)
	s, err := dev.d.control.DeviceSession(ctx, boxAddr, control.DeviceSessionRequest{Kind: control.DeviceSessionBackup})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	defer dev.d.control.DeviceEnd(ctx, boxAddr, s.ID, control.DeviceSessionEnd{Result: state.RunResultCancelled})
	// The snapshot id from the device is a prefix; the box's full name.
	var full string
	ents, _ := os.ReadDir(filepath.Join(box.d.setLocalRepo(s.SetID), "snapshots"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), snapshot) {
			full = e.Name()
		}
	}
	if full == "" {
		t.Fatalf("snapshot %s not on the box", snapshot)
	}
	req := func(method, path, body string) int {
		c, err := dev.d.tun.Net().DialContextTCPAddrPort(ctx, netip.AddrPortFrom(boxAddr, 8000))
		if err != nil {
			t.Fatalf("dial storage: %v", err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: box\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", method, path, len(body), body)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"DELETE", "/snapshots/" + full, http.StatusForbidden},
		{"POST", "/snapshots/" + full, http.StatusForbidden},
		{"POST", "/keys/" + strings.Repeat("a", 64), http.StatusForbidden},
		{"POST", "/config", http.StatusForbidden},
		{"DELETE", "/config", http.StatusForbidden},
		{"DELETE", "/data/" + strings.Repeat("b", 64), http.StatusForbidden},
		{"GET", "/../sets/x/config", http.StatusNotFound},
	} {
		if got := tc.want; req(tc.method, tc.path, "x") != got {
			t.Errorf("%s %s: want %d", tc.method, tc.path, got)
		}
	}
	if _, err := os.Stat(filepath.Join(box.d.setLocalRepo(s.SetID), "snapshots", full)); err != nil {
		t.Fatalf("the snapshot is gone: %v", err)
	}
	// The device's own tunnel address listens on nothing.
	devAddr := tunnel.DeriveAddress(dev.d.ownPub)
	for _, port := range []uint16{8000, 8001} {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := box.d.tun.Net().DialContextTCPAddrPort(cctx, netip.AddrPortFrom(devAddr, port))
		cancel()
		if err == nil {
			c.Close()
			t.Errorf("the device listens on %d", port)
		}
	}
}

// TestDeviceWrongCode: a code the box never made, and a correct code with
// one character changed, find nothing; no link is stored.
func TestDeviceWrongCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-a"})
	if err != nil {
		t.Fatal(err)
	}
	// Change one character of the 10 (keeping the check valid is not
	// needed: a wrong code is either malformed or finds no mailbox).
	code := []byte(en.Code)
	for i, c := range code {
		if c != '-' && c != ' ' {
			// The code is shown lowercase; parsing lowercases too.
			if c == 'x' || c == 'X' {
				code[i] = 'y'
			} else {
				code[i] = 'x'
			}
			break
		}
	}
	_, err = dev.api.Enrol(ctx, string(code))
	if err == nil {
		t.Fatal("a wrong code enrolled")
	}
	if s, err := dev.api.EnrolStatus(ctx); err == nil && s.State != localapi.LinkNone {
		t.Fatalf("a link was stored: %+v", s)
	}
	// The box's enrolment still waits.
	if e, err := box.api.Enrolment(ctx, en.ID); err != nil || e.State != localapi.EnrolWaiting {
		t.Fatalf("box enrolment = %+v, %v", e, err)
	}
	// A device code typed into the box's accept says where it belongs
	// (§24.3.2), and the enrolment it names is untouched.
	if _, err := box.api.Accept(ctx, en.Code, 1<<30); err == nil || !strings.Contains(err.Error(), "bwf enrol") {
		t.Errorf("accept of a device code = %v, want a hint to bwf enrol", err)
	}
	// Garbage is refused before any rendezvous call.
	if _, err := dev.api.Enrol(ctx, "not a code"); err == nil {
		t.Fatal("garbage enrolled")
	}
	// The right code still works after the failures.
	if _, err := dev.api.Enrol(ctx, en.Code); err != nil {
		t.Fatalf("the right code: %v", err)
	}
}

// TestDeviceSessionsIsolated: two devices; one cannot renew or end the
// other's session, nor reach the other's set; partner routes refuse
// devices.
func TestDeviceSessionsIsolated(t *testing.T) {
	t.Parallel()
	needRestic(t)
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	a := w.newBox("laptop-a", deviceConfig)
	b := w.newBox("laptop-b", deviceConfig)
	dvA := enrolDevice(t, box, a, "laptop-a")
	dvB := enrolDevice(t, box, b, "laptop-b")
	if dvA.SetID == dvB.SetID {
		t.Fatal("two devices share a set")
	}
	boxAddr := tunnel.DeriveAddress(box.d.ownPub)
	var sB control.DeviceSession
	waitFor(t, 60*time.Second, "b gets a session", func() bool {
		var err error
		sB, err = b.d.control.DeviceSession(ctx, boxAddr, control.DeviceSessionRequest{Kind: control.DeviceSessionRead})
		return err == nil
	})
	if sB.SetID != dvB.SetID {
		t.Fatalf("b's session is for %s, want %s", sB.SetID, dvB.SetID)
	}
	// a uses b's session id.
	_, err := a.d.control.DeviceRenew(ctx, boxAddr, sB.ID)
	var re *control.ResponseError
	if !errors.As(err, &re) || re.Status != http.StatusNotFound {
		t.Fatalf("renew of another device's session: %v", err)
	}
	if err := a.d.control.DeviceEnd(ctx, boxAddr, sB.ID, control.DeviceSessionEnd{Result: state.RunResultOK}); !errors.As(err, &re) || re.Status != http.StatusNotFound {
		t.Fatalf("end of another device's session: %v", err)
	}
	// b's session is still there.
	if _, err := b.d.control.DeviceRenew(ctx, boxAddr, sB.ID); err != nil {
		t.Fatalf("b's own renew: %v", err)
	}
	// a's config names a's set only.
	cfg, err := a.d.control.DeviceConfig(ctx, boxAddr)
	if err != nil || cfg.SetID != dvA.SetID {
		t.Fatalf("a's config = %+v, %v", cfg, err)
	}
	// A partner route from a device is refused.
	if _, err := a.d.control.Status(ctx, boxAddr, 1); !errors.As(err, &re) || re.Status != http.StatusForbidden {
		t.Fatalf("partner status from a device: %v", err)
	}
	// a's storage requests go to a's repository: with no session of its
	// own it gets nothing, although b has one.
	c, err := a.d.tun.Net().DialContextTCPAddrPort(ctx, netip.AddrPortFrom(boxAddr, 8000))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /config HTTP/1.1\r\nHost: box\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a without a session: %d", resp.StatusCode)
	}
	_ = b.d.control.DeviceEnd(ctx, boxAddr, sB.ID, control.DeviceSessionEnd{Result: state.RunResultOK})
}

// TestDeviceRevokeCutsLiveSession: a revoke ends a session in use and
// closes the device's open storage connection at once.
func TestDeviceRevokeCutsLiveSession(t *testing.T) {
	t.Parallel()
	needRestic(t)
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	dv := enrolDevice(t, box, dev, "laptop-a")
	boxAddr := tunnel.DeriveAddress(box.d.ownPub)
	var s control.DeviceSession
	waitFor(t, 60*time.Second, "a session (the repository is initialised)", func() bool {
		var err error
		s, err = dev.d.control.DeviceSession(ctx, boxAddr, control.DeviceSessionRequest{Kind: control.DeviceSessionBackup})
		return err == nil
	})
	c, err := dev.d.tun.Net().DialContextTCPAddrPort(ctx, netip.AddrPortFrom(boxAddr, 8000))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	br := bufio.NewReader(c)
	get := func() (int, error) {
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprintf(c, "GET /config HTTP/1.1\r\nHost: box\r\n\r\n"); err != nil {
			return 0, err
		}
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, err := get(); err != nil || code != http.StatusOK {
		t.Fatalf("GET /config in a session: %d, %v", code, err)
	}
	if _, err := box.api.RevokeDevice(ctx, dv.ID, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	if code, err := get(); err == nil {
		t.Fatalf("the open connection still answers after the revoke: %d", code)
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := dev.d.control.DeviceRenew(cctx, boxAddr, s.ID); err == nil {
		t.Fatal("the session was renewed after the revoke")
	}
}

// TestDeviceRoleRoutes: every route a device answers works without the
// box's storage and loops; box-only settings are refused.
func TestDeviceRoleRoutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", deviceConfig)
	if _, err := dev.api.Settings(ctx); err != nil {
		t.Fatalf("settings: %v", err)
	}
	if _, err := dev.api.Diagnose(ctx); err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if _, err := dev.api.Events(ctx); err != nil {
		t.Fatalf("events: %v", err)
	}
	if _, err := dev.api.Web(ctx); err != nil {
		t.Fatalf("web: %v", err)
	}
	if _, err := dev.api.RestoreStatus(ctx, "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("an unknown restore was found")
	}
	if _, err := dev.api.Alerts(ctx); !localapi.IsWrongRole(err) {
		t.Fatalf("alerts on a device: %v", err)
	}
	ds, err := dev.api.DeviceSelf(ctx)
	if err != nil || ds.Link.State != localapi.LinkNone || len(ds.Warnings) == 0 || ds.Warnings[0].Code != "not_enrolled" {
		t.Fatalf("device self = %+v, %v", ds, err)
	}
	for _, s := range []localapi.Settings{
		{ManualEndpoint: ptr("203.0.113.7:41820")},
		{LocalEndpoint: ptr("192.168.1.2:41820")},
		{Rendezvous: ptr("https://rv.example.org")},
		{MaxSetsPerFriend: ptr(3)},
		{DeviceStoreCapBytes: ptr(uint64(1))},
	} {
		if _, err := dev.api.UpdateSettings(ctx, s); !localapi.IsWrongRole(err) {
			t.Errorf("box setting %+v on a device: %v", s, err)
		}
	}
	// Run now without a link.
	if _, err := dev.api.DeviceRunNow(ctx); err == nil {
		t.Fatal("run now without a box")
	}
}

// TestBoxDeviceSettings: the box's device settings are checked.
func TestBoxDeviceSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	for _, bad := range []string{"home.example.org:41820", "192.168.1.2", "[fe80::1%eth0]:41820", "0.0.0.0:41820"} {
		if _, err := box.api.UpdateSettings(ctx, localapi.Settings{LocalEndpoint: ptr(bad)}); err == nil {
			t.Errorf("local_endpoint %q accepted", bad)
		}
	}
	s, err := box.api.UpdateSettings(ctx, localapi.Settings{LocalEndpoint: ptr("192.168.1.2:41820"), DeviceStoreCapBytes: ptr(uint64(1 << 30)),
		Alerts: &localapi.AlertSettings{DeviceBackupOldDays: ptr(14)}})
	if err != nil {
		t.Fatal(err)
	}
	if *s.LocalEndpoint != "192.168.1.2:41820" || *s.DeviceStoreCapBytes != 1<<30 || *s.Alerts.DeviceBackupOldDays != 14 {
		t.Fatalf("settings = %+v", s)
	}
	if _, err := box.api.UpdateSettings(ctx, localapi.Settings{Alerts: &localapi.AlertSettings{DeviceBackupOldDays: ptr(366)}}); err == nil {
		t.Fatal("device_backup_old_days 366 accepted")
	}
}

// TestDeviceConfirmNeedsWords: the device's confirm (POST
// /v1/enrol/confirm) is the step at which its user says the six words
// match; nothing is sent to the box and no peer is added before it.
// Without words_match: true it answers 400, and with a box key other than
// the one the words were made from it answers 409; in each case the link
// stays confirm_needed and the box's peer is not added. The real confirm
// then succeeds.
func TestDeviceConfirmNeedsWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-a"})
	if err != nil {
		t.Fatal(err)
	}
	de, err := dev.api.Enrol(ctx, en.Code)
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	// Wait until the device's reply is posted: before that a confirm is
	// 409 for another reason.
	waitFor(t, 20*time.Second, "the box sees the device's answer", func() bool {
		c, err := box.api.Enrolment(ctx, en.ID)
		return err == nil && c.State == localapi.EnrolConfirmNeeded
	})
	waitFor(t, 20*time.Second, "the device's reply is posted", func() bool {
		l := dev.d.store.Get().DeviceLink
		return l != nil && l.Setup == nil
	})
	boxKey := mustKey(t, de.BoxPublicKey)
	other := mustKey(t, dev.status().Box.PublicKey) // a valid key, not the box's
	unchanged := func(what string) {
		t.Helper()
		l := dev.d.store.Get().DeviceLink
		if l == nil || l.State != state.LinkConfirmNeeded || !l.ConfirmedAt.IsZero() {
			t.Fatalf("%s: the link changed: %+v", what, l)
		}
		if _, err := dev.d.tun.PeerStats(boxKey); !errors.Is(err, tunnel.ErrUnknownPeer) {
			t.Fatalf("%s: the box's peer was added (%v)", what, err)
		}
	}
	for _, c := range []struct {
		what, body string
		want       int
	}{
		{"no words_match", fmt.Sprintf(`{"box_public_key":%q}`, de.BoxPublicKey), http.StatusBadRequest},
		{"words_match false", fmt.Sprintf(`{"box_public_key":%q,"words_match":false}`, de.BoxPublicKey), http.StatusBadRequest},
		{"another box key", fmt.Sprintf(`{"box_public_key":%q,"words_match":true}`, other.String()), http.StatusConflict},
	} {
		if code, body := dev.rawCall(http.MethodPost, "/v1/enrol/confirm", c.body); code != c.want {
			t.Errorf("%s: confirm = %d %s, want %d", c.what, code, body, c.want)
		}
		unchanged(c.what)
	}
	if _, err := dev.api.EnrolConfirm(ctx, de.BoxPublicKey); err != nil {
		t.Fatalf("the real confirm: %v", err)
	}
	if l := dev.d.store.Get().DeviceLink; l == nil || l.State != state.LinkWaitingBox {
		t.Fatalf("after the confirm: %+v", l)
	}
	if _, err := dev.d.tun.PeerStats(boxKey); err != nil {
		t.Fatalf("after the confirm the box's peer is missing: %v", err)
	}
}
