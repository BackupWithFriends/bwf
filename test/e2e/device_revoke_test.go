package e2e

// Revoking a device, the lost or stolen laptop (contracts §24.8.4,
// §24.16, §24.19.2 items 5 and 6), the LAN without the rendezvous
// (§24.5.4), and the alert for a device that has not backed up
// (§24.15, task test 8).

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// TestDeviceRevoke: the owner revokes a laptop on the box. The device's
// access stops at once (an open session, an open storage connection, a new
// handshake), the set stays with its snapshots, destinations and the
// friend's copy, the laptop learns it was removed, and a reinstalled
// laptop can continue the same set.
func TestDeviceRevoke(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	b := w.startHome("box-b", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	d := w.startDevice("device-1", false, nil)
	// Copied to Box B, asked for (home only is the default, §25.3).
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"all_friends": true})
	setID, devID := deviceSetID(t, dev), jstr(dev, "id")
	src := srcDir(t, 61)
	d.setDeviceSources(src)
	d.deviceBackup(2 * time.Minute)
	remB := remoteSet(b, a.name, setID)
	a.waitMirrored(setID, remB, 120*time.Second)
	repoA, copyB := treeDigest(a.localRepo(setID)), treeDigest(remB)

	// Revoking asks for the name: a wrong one revokes nothing.
	if c, m := a.call(http.MethodPost, "/v1/devices/"+devID+"/revoke", map[string]any{"confirm_name": "Somebody else"}); c != http.StatusBadRequest {
		t.Errorf("revoke with the wrong name = %d %v, want 400", c, m)
	}
	if _, _, code := a.cli("not the name\n", "client", "revoke", "Client A"); code == 0 {
		t.Errorf("bwf client revoke with a wrong typed name succeeded")
	}
	if len(a.devices()) != 1 {
		t.Fatalf("a refused revoke removed the client")
	}

	// A device with a live session and an open storage connection.
	s := newStandIn(t, a, d)
	if !s.waitHandshake(30 * time.Second) {
		t.Fatal("the stand-in cannot reach the server")
	}
	sid, _, code, m := s.session("backup")
	if code != 200 {
		t.Fatalf("session = %d %v", code, m)
	}
	cx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := s.dial(cx, s.storage())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rd := bufio.NewReader(conn)
	get := func() (int, error) {
		conn.SetDeadline(time.Now().Add(6 * time.Second))
		if _, err := conn.Write([]byte("GET /config HTTP/1.1\r\nHost: bwf\r\n\r\n")); err != nil {
			return 0, err
		}
		resp, err := http.ReadResponse(rd, nil)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, _ = bufioDiscard(resp.Body)
		return resp.StatusCode, nil
	}
	if c, err := get(); err != nil || c != 200 {
		t.Fatalf("GET /config on the open connection = %d %v", c, err)
	}

	// Revoke on the box, with the typed name, on the CLI.
	start := time.Now()
	out := a.mustCLI("", "client", "revoke", "Client A", "--confirm-name", "Client A")
	t.Logf("bwf client revoke took %v:\n%s", time.Since(start).Round(time.Millisecond), out)
	s.setTimeout(6 * time.Second)

	// At once: no answer on the open connection, no new request, no
	// renewal, no new handshake.
	if c, err := get(); err == nil && c == 200 {
		t.Errorf("the client's open storage connection still works after the revoke")
	}
	if c := s.repo("GET", "/config", nil); c == 200 {
		t.Errorf("a new storage request works after the revoke")
	}
	if c, mm := s.ctl(http.MethodPost, "/v1/device/session/"+sid+"/renew", map[string]any{}); c == 200 {
		t.Errorf("renewing the session after the revoke = %d %v", c, mm)
	}
	if c, mm := s.ctl(http.MethodPost, "/v1/device/session", map[string]any{"kind": "backup"}); c == 200 {
		t.Errorf("a new session after the revoke = %d %v", c, mm)
	}
	fresh := newStandIn(t, a, d) // the same keys, a brand new handshake
	if fresh.waitHandshake(10 * time.Second) {
		t.Errorf("a new WireGuard handshake with the revoked key succeeded")
	}
	fresh.close()

	// The box: no device, the set stays as an ordinary set.
	if n := len(a.devices()); n != 0 {
		t.Errorf("%d clients after the revoke", n)
	}
	set := a.getSet(setID)
	if jstr(set, "device_id") != "" || jtime(set, "device_revoked_at").IsZero() {
		t.Errorf("the kept set should have no client and a revoke time: %v", set)
	}
	if jstr(set, "label") != "Client A" || runOf(set).Snapshots != 1 {
		t.Errorf("the kept set changed: label %q, %d snapshots", jstr(set, "label"), runOf(set).Snapshots)
	}
	if warningOf(set, "device_revoked") == nil {
		t.Errorf("the kept set has no device_revoked warning: %v", set["warnings"])
	}
	keepsEverything(t, "server repository after revoke", repoA, treeDigest(a.localRepo(setID)))
	keepsEverything(t, "friend's copy after revoke", copyB, treeDigest(remB))
	if p := a.partner(b.name); p.Connection != "connected" {
		t.Errorf("revoking a client disturbed the friend: %+v", p)
	}
	// The kept set can be restored from on the box, as any set (§24.8.2).
	a.localRestic(t, setID).restoreAndCompare(src)

	// The laptop finds out (the retired blob) and stops. The stand-in has the
	// same keys: it goes first.
	s.close()
	d.start()
	waitFor(t, 90*time.Second, "the client to learn it was revoked", func() string {
		if st := jstr(d.deviceSelf(), "link", "state"); st != "revoked" {
			return "link state " + st
		}
		return ""
	})
	if !strings.Contains(dump(d.deviceSelf()["warnings"]), "revoked") {
		t.Errorf("a revoked client shows no revoked warning: %v", d.deviceSelf()["warnings"])
	}
	prev := jtime(d.deviceRun(), "last_success_at")
	d.apiText(http.MethodPost, "/v1/device/run", map[string]any{})
	time.Sleep(6 * time.Second)
	if !jtime(d.deviceRun(), "last_success_at").Equal(prev) || runOf(a.getSet(setID)).Snapshots != 1 {
		t.Errorf("a revoked client still backs up: %v", d.deviceRun())
	}

	// A new enrolment of the same laptop continues the same set (§24.8.6):
	// forget, add the device again with --set, enrol, back up.
	sources := d.deviceSelf()["sources"]
	if _, e, c := d.cli("y\n", "connect", "--forget"); c != 0 {
		t.Fatalf("bwf connect --forget: exit %d %s", c, e)
	}
	if dump(d.deviceSelf()["sources"]) != dump(sources) {
		t.Errorf("forgetting the server lost the folders: %v -> %v", sources, d.deviceSelf()["sources"])
	}
	dev2 := enrolDevice(t, a, d, "Client A", map[string]any{"set": setID})
	if jstr(dev2, "set_id") != setID {
		t.Errorf("the reattached client has set %q, want the old %q", jstr(dev2, "set_id"), setID)
	}
	if set := a.getSet(setID); jstr(set, "device_id") != jstr(dev2, "id") || !jtime(set, "device_revoked_at").IsZero() {
		t.Errorf("the reattached set = %v", set)
	}
	if c, mm := a.call(http.MethodDelete, "/v1/sets/"+setID, nil); c != http.StatusConflict {
		t.Errorf("deleting a set that has a client = %d %v, want 409", c, mm)
	}
	// It continues the set only once the box's owner confirms it
	// (contracts §29.12); until then the laptop says it waits.
	if dev2["confirm_needed"] != true {
		t.Fatalf("the reattached client needs no confirmation: %v", dev2)
	}
	waitFor(t, 60*time.Second, "the client says it waits for its server", func() string {
		if out, _, _ := d.cli("", "connect", "status"); !strings.Contains(out, "Waiting for ") || !strings.Contains(out, " to confirm this computer") {
			return out
		}
		return ""
	})
	if out, _, _ := a.cli("", "status"); !strings.Contains(out, "waiting: Client A") {
		t.Errorf("bwf status on the server:\n%s", out)
	}
	if out := a.mustCLI("y\n", "client", "confirm", "Client A"); !strings.Contains(out, "Client A is confirmed") {
		t.Fatalf("bwf client confirm: %s", out)
	}
	waitFor(t, 60*time.Second, "the client learns it is confirmed", func() string {
		if out, _, _ := d.cli("", "connect", "status"); strings.Contains(out, "to confirm this computer") {
			return out
		}
		return ""
	})
	addFile(t, src, "after-reattach.bin", 40_000)
	d.deviceBackup(2 * time.Minute)
	if n := len(snapshotsJSON(t, a.localRestic(t, setID))); n != 2 {
		t.Errorf("after the reattach the set has %d snapshots, want the history plus one", n)
	}
	a.waitMirrored(setID, remB, 120*time.Second)
}

// bufioDiscard drains a response body.
func bufioDiscard(r interface{ Read([]byte) (int, error) }) (int64, error) {
	var n int64
	buf := make([]byte, 4096)
	for {
		k, err := r.Read(buf)
		n += int64(k)
		if err != nil {
			return n, nil
		}
	}
}

// TestDeviceReconnectWithoutRendezvous: the laptop is on the home network
// and the internet (the rendezvous) is down. After a restart it finds its
// box through the box's candidates it persisted, and backs up (§24.5.4,
// §24.19.2 item 6).
func TestDeviceReconnectWithoutRendezvous(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"home_only": true})
	setID := deviceSetID(t, dev)
	src := srcDir(t, 71)
	d.setDeviceSources(src)
	d.deviceBackup(2 * time.Minute)

	// The device has stored the box's candidates (§24.14.1).
	raw, _ := d.readDevice()
	var disk struct {
		DeviceLink struct {
			BoxCandidates []struct {
				Addr   string `json:"addr"`
				Source string `json:"source"`
			} `json:"box_candidates"`
		} `json:"device_link"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil || len(disk.DeviceLink.BoxCandidates) == 0 {
		t.Fatalf("the client stored no box_candidates (err %v, key present: %v)", err, strings.Contains(string(raw), "box_candidates"))
	}
	t.Logf("persisted candidates: %+v", disk.DeviceLink.BoxCandidates)

	// The rendezvous goes away: every request hangs until its client gives up.
	port := d.status().Box.UDPPort
	d.stop()
	// The hook must also return at cleanup: a handler that has not read
	// its request body is not told when its client goes away, so waiting
	// on the request's context alone would hold httptest.Server.Close
	// forever (as holdWaits does, a gate is closed at cleanup).
	gate := make(chan struct{})
	w.setHook(func(r *http.Request) {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() {
		w.setHook(nil)
		close(gate)
	})
	at := time.Now()
	d.cfg.UDPPort = &port
	d.start()
	waitFor(t, 40*time.Second, "the client to find its server without the meeting point", func() string {
		if c := jstr(d.deviceSelf(), "box", "connection"); c != "connected" {
			return "connection " + c
		}
		return ""
	})
	t.Logf("reconnected without the meeting point after %v", time.Since(at).Round(100*time.Millisecond))
	addFile(t, src, "offline-rendezvous.bin", 30_000)
	d.deviceBackup(2 * time.Minute)
	if n := runOf(a.getSet(setID)).Snapshots; n != 2 {
		t.Errorf("the server's set has %d snapshots, want 2", n)
	}
}

// TestDeviceBackupOldAlert (task test 8): "device not backed up for N
// days". One day is shortened to 2 s (Timing.HoldDay) and the period is 3
// days. The alert does not fire early, fires once and says so with the
// set as its repository, counts from the enrolment while there is no
// backup, clears with a backup, follows the per-device setting, and
// clears when the device is revoked.
func TestDeviceBackupOldAlert(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	wh := newWebhook(t)
	a := w.startHome("box-a", 2, func(tm *daemon.Timing) { setTiming(t, tm, "HoldDay", 2*time.Second) })
	a.putSettings(alertSettings(wh.URL, map[string]any{"device_backup_old_days": 3}))
	d := w.startDevice("device-1", false, nil)
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"home_only": true})
	setID, devID := deviceSetID(t, dev), jstr(dev, "id")
	if got := asInt(dev["backup_old_days_in_force"]); got != 3 {
		t.Errorf("backup_old_days_in_force = %d, want the server's 3", got)
	}

	// Not before 3 "days" (6 s) have passed since the enrolment: without a
	// backup the period counts from enrolled_at (§24.15).
	earliest := jtime(dev, "enrolled_at").Add(6 * time.Second)
	if early := time.Until(earliest) - time.Second; early > 0 {
		time.Sleep(early)
		if n := wh.count("device_backup_old", "started"); n != 0 {
			t.Fatalf("the alert fired before 3 days had passed since the connection: %v", wh.sequence())
		}
	}
	waitFor(t, 40*time.Second, "device_backup_old (never backed up)", func() string {
		if wh.count("device_backup_old", "started") < 1 {
			return dump(wh.sequence())
		}
		return ""
	})
	var first alertMsg
	for _, m := range wh.all() {
		if m.Condition == "device_backup_old" && m.State == "started" {
			first = m
			break
		}
	}
	if at := asTime(first.Time); at.Before(earliest.Add(-time.Second)) {
		t.Errorf("the alert was raised at %v, before enrolled_at + 3 days = %v", at, earliest)
	}
	if !strings.Contains(first.Message, "Client A") || !strings.Contains(strings.ToLower(first.Message), "first backup") {
		t.Errorf("the alert for a client that never backed up says %q", first.Message)
	}
	active := a.mustAPI(http.MethodGet, "/v1/alerts", nil)["active"]
	found := false
	l, _ := active.([]any)
	for _, e := range l {
		if jstr(e, "condition") == "device_backup_old" && jstr(e, "repository") == setID {
			found = true
		}
	}
	if !found {
		t.Errorf("GET /v1/alerts has no device_backup_old for set %s: %v", setID, active)
	}
	time.Sleep(5 * time.Second)
	if n := wh.count("device_backup_old", "started"); n != 1 {
		t.Errorf("the alert started %d times, want once: %v", n, wh.sequence())
	}

	// A backup clears it.
	src := srcDir(t, 81)
	d.setDeviceSources(src)
	d.deviceBackup(2 * time.Minute)
	waitFor(t, 20*time.Second, "the alert to clear after a backup", func() string {
		if wh.count("device_backup_old", "cleared") != 1 {
			return dump(wh.sequence())
		}
		return ""
	})

	// And it comes back when no backup follows for 3 days.
	waitFor(t, 40*time.Second, "the alert to return", func() string {
		if wh.count("device_backup_old", "started") != 2 {
			return dump(wh.sequence())
		}
		return ""
	})
	var second alertMsg
	for i, m := range wh.all() {
		if m.Condition == "device_backup_old" && m.State == "started" && i > 0 {
			second = m
		}
	}
	if !strings.Contains(second.Message, "Client A") || !strings.Contains(second.Message, "has not backed up") {
		t.Errorf("the second alert says %q", second.Message)
	}

	// The per-device period: off for this device, then the box's again.
	if c, m := a.call(http.MethodPut, "/v1/devices/"+devID, map[string]any{"backup_old_days": -1}); c/100 != 2 {
		t.Fatalf("PUT backup_old_days -1 = %d %v", c, m)
	}
	waitFor(t, 20*time.Second, "the alert to clear when the client's alert is off", func() string {
		if wh.count("device_backup_old", "cleared") != 2 {
			return dump(wh.sequence())
		}
		return ""
	})
	if c, m := a.call(http.MethodPut, "/v1/devices/"+devID, map[string]any{"backup_old_days": 400}); c/100 != 4 {
		t.Errorf("PUT backup_old_days 400 = %d %v, want 4xx", c, m)
	}
	if c, m := a.call(http.MethodPut, "/v1/devices/"+devID, map[string]any{"backup_old_days": 0}); c/100 != 2 {
		t.Fatalf("PUT backup_old_days 0 = %d %v", c, m)
	}
	waitFor(t, 40*time.Second, "the alert to return with the server's period", func() string {
		if wh.count("device_backup_old", "started") != 3 {
			return dump(wh.sequence())
		}
		return ""
	})

	// Revoking resolves it (and a revoked device is not alerted about).
	a.mustCLI("", "client", "revoke", "Client A", "--confirm-name", "Client A")
	waitFor(t, 20*time.Second, "the alert to clear at the revoke", func() string {
		if wh.count("device_backup_old", "cleared") != 3 {
			return dump(wh.sequence())
		}
		return ""
	})
	time.Sleep(8 * time.Second)
	if n := wh.count("device_backup_old", "started"); n != 3 {
		t.Errorf("a revoked client raised the alert again: %v", wh.sequence())
	}
}
