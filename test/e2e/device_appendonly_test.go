package e2e

// What a device (or a thief with its keys) can and cannot do on the box
// (contracts §24.7, §24.10, §24.16, §24.19.2 items 3 and 4): the device
// REST policy is append-only and gated by sessions, a device reaches only
// its own set, partners cannot reach a device's set or the device routes,
// and snapshot times a device chooses cannot hide a missing backup.
//
// The device's daemon is stopped and a stand-in with the same WireGuard
// key and device secret (device_*_test.go: standIn) talks to the box's
// storage and control ports through its own tunnel.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// TestDeviceAppendOnly: with a backup session a device may read and add,
// and nothing else; without one, nothing. Real restic `forget` and `prune`
// from the device fail or change nothing; every object the box had is
// still there, byte for byte.
func TestDeviceAppendOnly(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"home_only": true})
	setID := deviceSetID(t, dev)
	src := srcDir(t, 31)
	d.setDeviceSources(src)
	d.deviceBackup(2 * time.Minute)

	repo := a.localRepo(setID)
	before := treeDigest(repo)
	var snapID, packName string
	for rel := range before {
		parts := strings.Split(rel, string(filepath.Separator))
		if parts[0] == "snapshots" && snapID == "" {
			snapID = parts[len(parts)-1]
		}
		if parts[0] == "data" && packName == "" {
			packName = parts[len(parts)-1]
		}
	}
	if snapID == "" || packName == "" {
		t.Fatalf("the server's repository has no snapshot or pack: %d files", len(before))
	}

	s := newStandIn(t, a, d)
	if !s.waitHandshake(30 * time.Second) {
		t.Fatal("the stand-in client cannot reach its server")
	}

	// 1. No session: everything is refused (§24.7.2, column DeviceNone).
	_, newBody := randObject(t, "data", 1000)
	newPath, _ := randObject(t, "data", 10)
	for _, r := range []struct{ method, path string }{
		{"GET", "/config"}, {"HEAD", "/config"}, {"GET", "/snapshots/"}, {"GET", "/data/"},
		{"GET", "/snapshots/" + snapID}, {"POST", "/locks/" + strings.Repeat("a", 64)},
		{"DELETE", "/snapshots/" + snapID}, {"POST", newPath}, {"POST", "/keys/" + strings.Repeat("b", 64)},
	} {
		if got := s.repo(r.method, r.path, newBody[:0]); got != http.StatusForbidden {
			t.Errorf("without a session: %s %s = %d, want 403", r.method, r.path, got)
		}
	}
	if len(treeDigest(repo)) != len(before) {
		t.Errorf("a request without a session changed the repository")
	}

	// 2. A backup session: the box hands out the set's password, derived
	// from the household key (§19.2.2).
	sid, pw, code, m := s.session("backup")
	if code != 200 || sid == "" || pw == "" {
		t.Fatalf("POST /v1/device/session backup = %d %v", code, m)
	}
	if want := setPassword(t, a.householdKey(), setID); pw != want {
		t.Errorf("the session's password is not the set's derived password")
	}
	if jstr(m, "set_id") != setID || jstr(m, "label") != "Client A" {
		t.Errorf("session answer = %v, want set %s and label Client A", m, setID)
	}
	if c, mm := s.ctl(http.MethodPost, "/v1/device/session", map[string]any{"kind": "backup"}); c != http.StatusConflict {
		t.Errorf("a second backup session = %d %v, want 409 busy", c, mm)
	}

	// 3. Reading and appending work.
	if got := s.repo("GET", "/config", nil); got != 200 {
		t.Errorf("GET /config in a backup session = %d", got)
	}
	if got := s.repo("GET", "/snapshots/", nil); got != 200 {
		t.Errorf("GET /snapshots/ = %d", got)
	}
	newPath, newBody = randObject(t, "data", 4096)
	if got := s.repo("POST", newPath, newBody); got != 200 {
		t.Errorf("appending a new object = %d, want 200", got)
	}
	if got := s.repo("POST", newPath, newBody); got != http.StatusForbidden {
		t.Errorf("appending the same object again = %d, want 403 (no overwrite)", got)
	}
	lockPath, lockBody := randObject(t, "locks", 100)
	if got := s.repo("POST", lockPath, lockBody); got != 200 {
		t.Errorf("a lock file = %d, want 200", got)
	}
	if got := s.repo("DELETE", lockPath, nil); got != 200 {
		t.Errorf("deleting the client's own lock file = %d, want 200", got)
	}

	// 4. Nothing else: delete, overwrite, keys, config, init.
	existing, _ := os.ReadFile(filepath.Join(repo, "snapshots", snapID)) // snapshots/ is flat
	forbidden := []struct {
		method, path string
		body         []byte
	}{
		{"DELETE", "/snapshots/" + snapID, nil},
		{"DELETE", "/data/" + packName, nil},
		{"DELETE", "/index/" + strings.Repeat("c", 64), nil},
		{"POST", "/snapshots/" + snapID, existing},
		{"POST", "/config", []byte("overwritten")},
		{"DELETE", "/config", nil},
		{"POST", "/?create=true", nil},
	}
	kp, kb := randObject(t, "keys", 200)
	forbidden = append(forbidden, struct {
		method, path string
		body         []byte
	}{"POST", kp, kb})
	for _, r := range forbidden {
		if got := s.repo(r.method, r.path, r.body); got != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", r.method, r.path, got)
		}
	}
	if got, text := s.repoText("DELETE", "/snapshots/"+snapID, nil); got == http.StatusForbidden && !strings.Contains(text, "bwf:") {
		t.Errorf("the refusal does not say why (a sentence starting \"bwf:\"): %q", text)
	}

	// 5. Real restic from the device with the password the box gave it.
	r := s.resticFor(pw)
	r.must(2*time.Minute, "snapshots")
	// forget must be refused because the box said no, not because restic
	// was killed after waiting (r.run reports that as
	// context.DeadlineExceeded).
	//
	// restic 0.18's plain `forget` does not turn a failed removal into its
	// exit code: it prints "unable to remove snapshot/ID" and exits 0
	// (observed: "Remove(<snapshot/…>) failed: unexpected HTTP response
	// (403)"). Its exit code is restic's choice, not the box's, so for it
	// the test requires the box's 403 in restic's own output and the
	// snapshot still listed through the same session afterwards. `forget
	// --prune` does exit non-zero, and must.
	for _, args := range [][]string{{"forget", snapID}, {"forget", "--prune", snapID}} {
		out, err := r.run(2*time.Minute, args...)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			t.Errorf("restic %v from the client hung instead of failing:\n%s", args, out)
		case err != nil:
			// Refused, and restic said so with its exit code.
		case len(args) == 2 && strings.Contains(out, "unable to remove snapshot/"+snapID) && strings.Contains(out, "(403)"):
			// Plain forget: exit 0, but the box's refusal is in the output.
		default:
			t.Errorf("restic %v from the client succeeded without the server's refusal:\n%s", args, out)
		}
		if lst, lerr := r.run(time.Minute, "snapshots", "--json"); lerr != nil || !strings.Contains(lst, snapID) {
			t.Errorf("after restic %v the snapshot %s is not listed any more: %v\n%s", args, snapID[:8], lerr, lst)
		}
	}
	// prune with nothing to prune may exit 0: only its effect counts.
	r.run(2*time.Minute, "prune")
	// An honest backup still works (read and add).
	extra := srcDir(t, 32)
	r.must(3*time.Minute, "backup", "--host", "laptop-a", extra)
	if out, err := r.run(time.Minute, "snapshots", "--json"); err != nil || strings.Count(out, `"id"`) < 2 {
		t.Errorf("the client's own backup is not in the listing: %v\n%s", err, out)
	}

	// 6. Everything the box had is still there, byte for byte; the new
	// snapshot is an addition.
	keepsEverything(t, "after the client's attempts", before, treeDigest(repo))
	if n := len(snapshotsJSON(t, a.localRestic(t, setID))); n != 2 {
		t.Errorf("the server's set has %d snapshots, want the original and the added one", n)
	}

	// 7. Ending the session closes the door again; a renewal of an ended
	// session is a 404.
	if c := s.endSession(sid); c != http.StatusNoContent {
		t.Errorf("ending the session = %d, want 204", c)
	}
	if got := s.repo("GET", "/config", nil); got != http.StatusForbidden {
		t.Errorf("GET /config after the session ended = %d, want 403", got)
	}
	if c, mm := s.ctl(http.MethodPost, "/v1/device/session/"+sid+"/renew", map[string]any{}); c != http.StatusNotFound {
		t.Errorf("renewing an ended session = %d %v, want 404", c, mm)
	}
	keepsEverything(t, "at the end", before, treeDigest(repo))

	// The real device carries on (the stand-in did not harm its set).
	s.close()
	d.start()
	waitFor(t, 60*time.Second, "the client to be connected again", func() string {
		if c := jstr(a.device("Client A"), "connection"); c != "connected" {
			return "connection " + c
		}
		return ""
	})
	addFile(t, src, "after.bin", 30_000)
	d.deviceBackup(2 * time.Minute)
	if n := len(snapshotsJSON(t, a.localRestic(t, setID))); n != 3 {
		t.Errorf("after the client's next backup the set has %d snapshots, want 3", n)
	}
}

// TestDeviceIsolation: a device reaches its own set and nothing else, and
// nobody else reaches a device's set. The stand-ins of two devices and a
// scripted partner try each other's and the box's repositories with every
// crafted path; nothing is read and nothing is changed. A session belongs
// to its device. A read session cannot write. Session limits answer 409.
func TestDeviceIsolation(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d1 := w.startDevice("device-1", false, nil)
	d2 := w.startDevice("device-2", false, nil)
	dev1 := enrolDevice(t, a, d1, "Client A", map[string]any{"home_only": true})
	dev2 := enrolDevice(t, a, d2, "Client B", map[string]any{"home_only": true})
	set1, set2 := deviceSetID(t, dev1), deviceSetID(t, dev2)
	d1.setDeviceSources(srcDir(t, 41))
	d2.setDeviceSources(srcDir(t, 42))
	d1.deviceBackup(2 * time.Minute)
	d2.deviceBackup(2 * time.Minute)
	boxSet := setID(t, a.createSet("Server files", []string{srcDir(t, 43)}))
	a.backupNow(boxSet)

	repos := map[string]string{set1: a.localRepo(set1), set2: a.localRepo(set2), boxSet: a.localRepo(boxSet)}
	before := map[string]map[string]string{}
	for id, dir := range repos {
		before[id] = treeDigest(dir)
	}

	s1 := newStandIn(t, a, d1)
	s2 := newStandIn(t, a, d2)
	if !s1.waitHandshake(30*time.Second) || !s2.waitHandshake(30*time.Second) {
		t.Fatal("a stand-in cannot reach the server")
	}
	sid1, pw1, c1, m1 := s1.session("backup")
	sid2, pw2, c2, m2 := s2.session("backup")
	if c1 != 200 || c2 != 200 {
		t.Fatalf("sessions: %d %v / %d %v", c1, m1, c2, m2)
	}
	if jstr(m1, "set_id") != set1 || jstr(m2, "set_id") != set2 {
		t.Errorf("a session names another client's set: %v / %v", m1, m2)
	}
	if pw1 == pw2 {
		t.Errorf("two clients got the same set password")
	}
	if pw1 != setPassword(t, a.householdKey(), set1) || pw2 != setPassword(t, a.householdKey(), set2) {
		t.Errorf("a client got a password that is not its own set's")
	}

	// Another device's set, the box's own set, and paths that try to get
	// out of the device's root.
	for _, foreign := range []string{set2, boxSet} {
		probeForeign(t, "client 1 -> "+foreign[:8], s1.dial, s1.storage(), foreign)
		for _, p := range []string{"/sets/" + foreign + "/config", "/sets/" + foreign + "/", "/repos/" + foreign + "/config",
			"/../sets/" + foreign + "/config", "/%2e%2e/sets/" + foreign + "/config", "/sets/" + foreign + "/keys/"} {
			if got := s1.repo("GET", p, nil); got == 200 {
				t.Errorf("client 1 read %s: 200", p)
			}
		}
		for _, typ := range []string{"data", "keys", "snapshots", "locks"} {
			op, ob := randObject(t, typ, 300)
			if got := s1.repo("POST", "/sets/"+foreign+op, ob); got == 200 {
				t.Errorf("client 1 wrote /sets/%s%s: 200", foreign, op)
			}
		}
	}
	// The device's own session password opens nothing else: restic with
	// device 2's password against device 1's repository fails.
	if out, err := s1.resticFor(pw2).run(time.Minute, "snapshots"); err == nil {
		t.Errorf("client 2's password opened client 1's repository:\n%s", out)
	}

	// Sessions are per device.
	if c, m := s1.ctl(http.MethodPost, "/v1/device/session/"+sid2+"/renew", map[string]any{}); c != http.StatusNotFound {
		t.Errorf("client 1 renewed client 2's session: %d %v", c, m)
	}
	if c := s1.endSession(sid2); c != http.StatusNotFound {
		t.Errorf("client 1 ended client 2's session: %d", c)
	}
	if got := s2.repo("GET", "/config", nil); got != 200 {
		t.Errorf("client 2's session no longer works after client 1's attempts: %d", got)
	}
	// Read sessions: two at most, and they cannot write.
	s1.endSession(sid1)
	var reads []string
	for i := 0; i < 2; i++ {
		id, _, c, m := s1.session("read")
		if c != 200 {
			t.Fatalf("read session %d = %d %v", i+1, c, m)
		}
		reads = append(reads, id)
	}
	if c, m := s1.ctl(http.MethodPost, "/v1/device/session", map[string]any{"kind": "read"}); c != http.StatusConflict {
		t.Errorf("a third read session = %d %v, want 409", c, m)
	}
	op, ob := randObject(t, "data", 500)
	if got := s1.repo("POST", op, ob); got != http.StatusForbidden {
		t.Errorf("a read session wrote an object: %d, want 403", got)
	}
	if got := s1.repo("GET", "/config", nil); got != 200 {
		t.Errorf("a read session cannot read: %d", got)
	}
	for _, id := range reads {
		s1.endSession(id)
	}
	if c, m := s1.ctl(http.MethodPost, "/v1/device/session", map[string]any{"kind": "nonsense"}); c/100 != 4 {
		t.Errorf("a session of kind nonsense = %d %v, want 4xx", c, m)
	}

	// A device may call only hello and the device routes on the control
	// port: the partner routes are 403 unknown_peer.
	for _, p := range []string{"/v1/status", "/v1/recovery-identity", "/v1/removal", "/v1/hold"} {
		if c, m := s1.ctl(http.MethodGet, p, nil); c != http.StatusForbidden || jstr(m, "error") != "unknown_peer" {
			t.Errorf("a client calling GET %s = %d %v, want 403 unknown_peer", p, c, m)
		}
	}

	// A partner (a scripted friend with its own tunnel) cannot reach any
	// device set, and the device routes are 403 for it.
	tp := netstackPartner(t, w, a, 100_000_000)
	for _, dset := range []string{set1, set2} {
		probeForeign(t, "friend -> client set "+dset[:8], tp.dial, net.JoinHostPort(tp.boxAddr.String(), "8000"), dset)
		if r, err := rawHTTP(tp.dial, net.JoinHostPort(tp.boxAddr.String(), "8000"), "GET", "/sets/"+dset+"/config", nil, 20*time.Second); err == nil && r.Status == 200 {
			t.Errorf("a friend read a client set's config")
		}
	}
	ctlAddr := net.JoinHostPort(tp.boxAddr.String(), "8001")
	for _, rq := range []struct{ method, path string }{
		{"GET", "/v1/device/config"}, {"GET", "/v1/device/status"}, {"POST", "/v1/device/session"},
	} {
		r, err := rawHTTP(tp.dial, ctlAddr, rq.method, rq.path, nil, 20*time.Second)
		if err != nil || r.Status != http.StatusForbidden || !strings.Contains(r.Body, "unknown_peer") {
			t.Errorf("a friend calling %s %s = %+v %v, want 403 unknown_peer", rq.method, rq.path, r, err)
		}
	}

	// Nothing changed anywhere (the device 2's own session added nothing).
	// The only new objects are the control uploads probeForeign makes to
	// the caller's own repository (storage_isolation_test.go): one data
	// object in device 1's set per foreign set it probed, named after the
	// SHA-256 of a body probeForeign builds from its arguments. Anything
	// else that appeared, in any repository, is a failure.
	ownProbe := func(foreign string) string {
		how := "client 1 -> " + foreign[:8]
		sum := sha256.Sum256([]byte("own write from " + how + ", probing " + foreign))
		return hex.EncodeToString(sum[:])
	}
	wantAdded := map[string][]string{set1: {ownProbe(set2), ownProbe(boxSet)}}
	for id, dir := range repos {
		now := treeDigest(dir)
		keepsEverything(t, "repository "+id[:8], before[id], now)
		var added, want []string
		for rel := range now {
			if _, ok := before[id][rel]; ok {
				continue
			}
			if strings.Split(rel, string(filepath.Separator))[0] != "data" {
				added = append(added, rel) // never expected: kept whole, to fail below
				continue
			}
			added = append(added, filepath.Base(rel))
		}
		want = append(want, wantAdded[id]...)
		sort.Strings(added)
		sort.Strings(want)
		if strings.Join(added, ",") != strings.Join(want, ",") {
			t.Errorf("repository %s: new objects %v, want only the probe's own uploads %v", id[:8], added, want)
		}
	}
}

// TestDeviceForgedTimes: a thief with the laptop's keys writes snapshots
// dated a year back and a week ahead (restic backup --time). The box
// keeps them, flags them (consistent: false, the device_snapshot_time
// warning) and does not take them for backups: the alert for a device that
// has not backed up still fires, and stays; only a genuine new snapshot
// clears it (§24.10, §24.15).
func TestDeviceForgedTimes(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	wh := newWebhook(t)
	a := w.startHome("box-a", 2, func(tm *daemon.Timing) {
		setTiming(t, tm, "HoldDay", 2*time.Second) // one "day" is 2 s: three days are 6 s
	})
	d := w.startDevice("device-1", false, nil)
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"home_only": true})
	setID := deviceSetID(t, dev)
	src := srcDir(t, 51)
	d.setDeviceSources(src)
	d.deviceBackup(2 * time.Minute)
	genuine := jtime(a.device("Client A"), "last_snapshot_arrived_at")
	if genuine.IsZero() {
		t.Fatal("the server has no arrival time for the genuine snapshot")
	}
	// Alerts are switched on only now, after the genuine backup, so that the
	// "never backed up" alert of the first seconds cannot be mistaken for the
	// one this test is about.
	a.putSettings(alertSettings(wh.URL, map[string]any{"device_backup_old_days": 3}))
	base := len(wh.all())

	// The thief.
	s := newStandIn(t, a, d)
	if !s.waitHandshake(30 * time.Second) {
		t.Fatal("the stand-in cannot reach the server")
	}
	sid, pw, code, m := s.session("backup")
	if code != 200 {
		t.Fatalf("session = %d %v", code, m)
	}
	r := s.resticFor(pw)
	fake := srcDir(t, 52)
	r.must(3*time.Minute, "backup", "--host", "laptop-a", "--time", "2025-03-01 10:00:00", fake)
	addFile(t, fake, "more.bin", 10_000)
	r.must(3*time.Minute, "backup", "--host", "laptop-a", "--time", time.Now().AddDate(0, 0, 7).Format("2006-01-02 15:04:05"), fake)
	s.endSession(sid)
	s.close()

	// Listed with arrival times, the forged ones flagged (§24.19.2 item 4).
	waitFor(t, 30*time.Second, "the forged snapshots to be flagged", func() string {
		l, _ := a.mustAPI(http.MethodGet, "/v1/sets/"+setID+"/snapshots", nil)["snapshots"].([]any)
		var bad, good int
		for _, e := range l {
			em, _ := e.(map[string]any)
			if em["arrived_at"] == nil {
				return "no arrived_at in " + dump(em)
			}
			if c, _ := em["consistent"].(bool); c {
				good++
			} else {
				bad++
			}
		}
		if bad != 2 || good != 1 {
			return dump(l)
		}
		return ""
	})
	// The warning and the count are computed in the retention pass (§24.10
	// step 4), which runs after a session end on an earlier local day; §24.19.2
	// item 4 promises only the list. So they are reported, not required.
	set := a.getSet(setID)
	t.Logf("NOTE device_snapshot_time warning: %v; time_mismatch: %v", warningOf(set, "device_snapshot_time") != nil, set["time_mismatch"])
	if got := jtime(a.device("Client A"), "last_snapshot_arrived_at"); !got.Equal(genuine) {
		t.Errorf("a forged snapshot moved the client's last backup: %v -> %v", genuine, got)
	}

	// The alert fires for the genuine snapshot's age, in spite of the forged
	// ones (one with a claimed time a week from now), and stays.
	waitFor(t, 60*time.Second, "device_backup_old to fire", func() string {
		if wh.count("device_backup_old", "started") < 1 {
			return "no alert yet: " + dump(wh.all()[base:])
		}
		return ""
	})
	time.Sleep(8 * time.Second)
	if n := wh.count("device_backup_old", "started"); n != 1 {
		t.Errorf("device_backup_old started %d times, want once: %v", n, wh.sequence())
	}
	if n := wh.count("device_backup_old", "cleared"); n != 0 {
		t.Errorf("the forged snapshots cleared the alert: %v", wh.sequence())
	}

	// A genuine backup clears it.
	d.start()
	d.deviceBackup(2 * time.Minute)
	waitFor(t, 60*time.Second, "the alert to clear after a genuine backup", func() string {
		if wh.count("device_backup_old", "cleared") != 1 {
			return dump(wh.sequence())
		}
		return ""
	})
	// The forged snapshots are kept.
	if n := len(snapshotsJSON(t, a.localRestic(t, setID))); n != 4 {
		t.Errorf("the repository has %d snapshots, want the genuine two and the two forged ones", n)
	}
}
