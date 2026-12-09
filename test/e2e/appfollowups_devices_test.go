package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Owner follow-ups after laptop app slice 1 (contracts §25.2, §25.3,
// §25.9): a device's set goes nowhere but the box until friends are
// picked, a box's default storage limit is copied to each new device,
// and a laptop that fills its limit is told so in plain words, until the
// limit is raised and a backup succeeds.

// TestAppFollowupsDeviceHomeOnlyAndLimit drives it through the API (and
// the CLI for the wording of `bwf device list`).
func TestAppFollowupsDeviceHomeOnlyAndLimit(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	b := w.startHome("box-b", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	const limit = 100_000 // below one backup of srcDir (300 KB of random data)
	if code, m := a.call(http.MethodPut, "/v1/settings", map[string]any{"device_default_quota_bytes": limit}); code != 200 {
		t.Fatalf("PUT device_default_quota_bytes = %d %v", code, m)
	}

	// No friend named: home only, with the default limit copied.
	enr := a.mustAddDevice("Laptop A", nil)
	if !asBool(enr["home_only"]) || asBool(enr["all_friends"]) || asUint(enr["quota_bytes"]) != limit {
		t.Fatalf("an enrolment without friends: %s", dump(enr))
	}
	// A later change of the default does not reach the waiting enrolment.
	a.call(http.MethodPut, "/v1/settings", map[string]any{"device_default_quota_bytes": 0})
	if out, _, code := a.cli("", "client", "list"); code != 0 || !strings.Contains(out, "copies: home only  limit: 100 KB") {
		t.Errorf("bwf device list: %d\n%s", code, out)
	}
	// Enrol (the helper adds the enrolment itself, so cancel this one).
	if code, _ := a.call(http.MethodDelete, "/v1/devices/enrolments/"+jstr(enr, "id"), nil); code/100 != 2 {
		t.Fatalf("cancel enrolment: %d", code)
	}
	a.call(http.MethodPut, "/v1/settings", map[string]any{"device_default_quota_bytes": limit})
	d := w.startDevice("device-1", false, nil)
	dev := enrolDevice(t, a, d, "Laptop A", nil)
	if !asBool(dev["home_only"]) || asUint(dev["quota_bytes"]) != limit {
		t.Fatalf("the device: %s", dump(dev))
	}
	if dests, _ := dev["destinations"].([]any); dests == nil || len(dests) != 0 {
		t.Errorf("destinations of a home-only device: %v", dev["destinations"])
	}
	set := a.getSet(deviceSetID(t, dev))
	if dests, _ := set["destinations"].([]any); asBool(set["all_friends"]) || len(dests) != 0 {
		t.Errorf("the device's set goes to friends: %s", dump(set))
	}

	// The first backup does not fit: the laptop is told why, in words.
	d.setDeviceSources(srcDir(t, 301))
	prev := jtime(d.deviceRun(), "last_run_at")
	d.startDeviceRun()
	waitFor(t, 3*time.Minute, "the refused backup", func() string {
		r := d.deviceRun()
		if jstr(r, "state") == "running" || !jtime(r, "last_run_at").After(prev) || jstr(r, "last_error") == "" {
			return dump(r)
		}
		return ""
	})
	msg := jstr(d.deviceRun(), "last_error")
	if !strings.Contains(msg, "has no more space for this computer: its storage limit there is 100 KB and ") {
		t.Errorf("the refused backup's error: %q", msg)
	}
	if !strings.Contains(msg, "Ask") || !strings.Contains(msg, "owner to raise it") {
		t.Errorf("the error does not say what to do: %q", msg)
	}
	waitFor(t, time.Minute, "the box_full warning", func() string {
		self := d.deviceSelf()
		if !strings.Contains(dump(self["warnings"]), "box_full") {
			return dump(self["warnings"])
		}
		if bv, _ := self["box_view"].(map[string]any); jstr(bv, "store_full") != "quota" || asUint(bv["quota_bytes"]) != limit {
			return dump(bv)
		}
		return ""
	})
	if dv := a.device("Laptop A"); dv == nil {
		t.Fatal("the device is gone")
	}

	// The owner raises the limit; the next backup succeeds and the
	// warning goes.
	if code, m := a.call(http.MethodPut, "/v1/devices/Laptop%20A", map[string]any{"quota_bytes": 50_000_000}); code != 200 {
		t.Fatalf("raise the limit: %d %v", code, m)
	}
	d.deviceBackup(3 * time.Minute)
	waitFor(t, time.Minute, "the box_full warning clears", func() string {
		self := d.deviceSelf()
		bv, _ := self["box_view"].(map[string]any)
		if strings.Contains(dump(self["warnings"]), "box_full") || jstr(bv, "store_full") != "" || asUint(bv["used_bytes"]) == 0 {
			return dump(self["warnings"]) + dump(bv)
		}
		return ""
	})

	// The real CLI without flags (not a terminal): home only, with the
	// hint, and the box's default limit.
	out, errOut, code := a.cli("", "client", "add", "Laptop C", "--no-wait")
	if code != 0 || !strings.Contains(out, "Copies: home only.") || !strings.Contains(out, `bwf set edit "Laptop C" --to FRIEND`) ||
		!strings.Contains(out, "Storage limit: 100 KB.") {
		t.Errorf("bwf device add without flags: %d\n%s\n%s", code, out, errOut)
	}

	// Picking a friend later copies the set there.
	if out, errOut, code := a.cli("", "set", "edit", "Laptop A", "--to", b.name); code != 0 {
		t.Fatalf("bwf set edit --to: %d %s %s", code, out, errOut)
	}
	dv := a.device("Laptop A")
	if asBool(dv["home_only"]) || dump(dv["destinations"]) != dump([]any{b.name}) {
		t.Errorf("the device after picking a friend: %s", dump(dv))
	}
}
