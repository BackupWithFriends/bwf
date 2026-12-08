package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/household"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
)

// Owner follow-ups after laptop app slice 1 (contracts §25): devices.

// enrolDeviceWith is enrolDevice with a chosen add request.
func enrolDeviceWith(t *testing.T, box, dev *testBox, req localapi.DeviceAddRequest) localapi.Device {
	t.Helper()
	ctx := context.Background()
	en, err := box.api.AddDevice(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	de, err := dev.api.Enrol(ctx, en.Code)
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	var cand localapi.Enrolment
	waitFor(t, 20*time.Second, "the box sees the device's answer", func() bool {
		cand, err = box.api.Enrolment(ctx, en.ID)
		return err == nil && cand.State == localapi.EnrolConfirmNeeded
	})
	if _, err := dev.api.EnrolConfirm(ctx, de.BoxPublicKey); err != nil {
		t.Fatalf("device confirm: %v", err)
	}
	dv, err := box.api.ConfirmEnrolment(ctx, en.ID, cand.PublicKey)
	if err != nil {
		t.Fatalf("box confirm: %v", err)
	}
	return dv
}

// TestDeviceAddHomeOnlyAndQuota: a new device's set is home only unless
// the request names friends (contracts §25.3); its storage limit is the
// request's, else the box's default for new devices at that moment, and
// it is copied to the device at the confirm (§25.2).
func TestDeviceAddHomeOnlyAndQuota(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	friend := w.newBox("Friend", deviceBoxConfig)
	pairBoxes(t, box, friend)
	fid := box.onlyPartner().ID

	// No choice: home only, no limit.
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "Laptop A"})
	if err != nil {
		t.Fatal(err)
	}
	if !en.HomeOnly || en.AllFriends || len(en.Destinations) != 0 || en.QuotaBytes != 0 {
		t.Fatalf("a device added without a choice: %+v", en)
	}
	// The box's default for new devices; refused beyond MaxQuota.
	if _, err := box.api.UpdateSettings(ctx, localapi.Settings{DeviceDefaultQuotaBytes: ptr(uint64(localapi.MaxQuota) + 1)}); err == nil {
		t.Fatal("a default limit beyond MaxQuota was accepted")
	}
	s, err := box.api.UpdateSettings(ctx, localapi.Settings{DeviceDefaultQuotaBytes: ptr(uint64(50e9))})
	if err != nil || *s.DeviceDefaultQuotaBytes != 50e9 {
		t.Fatalf("default limit: %+v %v", s.DeviceDefaultQuotaBytes, err)
	}
	en, err = box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "Laptop B", Destinations: &[]string{fid}})
	if err != nil {
		t.Fatal(err)
	}
	if en.HomeOnly || en.AllFriends || len(en.Destinations) != 1 || en.Destinations[0] != "Friend" || en.QuotaBytes != 50e9 {
		t.Fatalf("a device for one friend with the default limit: %+v", en)
	}
	en, err = box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "Laptop C", AllFriends: ptr(true), QuotaBytes: ptr(uint64(0))})
	if err != nil {
		t.Fatal(err)
	}
	if !en.AllFriends || en.HomeOnly || en.QuotaBytes != 0 {
		t.Fatalf("every friend, no limit: %+v", en)
	}
	if _, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "Laptop D", QuotaBytes: ptr(uint64(localapi.MaxQuota) + 1)}); err == nil {
		t.Fatal("a limit beyond MaxQuota was accepted")
	}
	// The list shows each enrolment's choice.
	l, err := box.api.Devices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range l.PendingEnrolments {
		got[e.Name] = fmt.Sprintf("%s/%d", localapi.Copies(e.AllFriends, e.HomeOnly, e.Destinations), e.QuotaBytes)
	}
	want := map[string]string{"Laptop A": "home only/0", "Laptop B": "Friend/50000000000", "Laptop C": "every friend/0"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("enrolment %s: %q, want %q", k, got[k], v)
		}
	}
	// A device's settings refuse the box's default limit.
	dev := w.newBox("laptop-a", deviceConfig)
	if _, err := dev.api.UpdateSettings(ctx, localapi.Settings{DeviceDefaultQuotaBytes: ptr(uint64(1))}); !localapi.IsWrongRole(err) {
		t.Fatalf("device_default_quota_bytes on a device: %v", err)
	}
}

// TestDeviceConfirmCopiesQuota: the confirmed device gets the limit
// resolved at add; a later change of the default changes no device; its
// set is home only and the device view says so (contracts §25.2, §25.3).
func TestDeviceConfirmCopiesQuota(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	if _, err := box.api.UpdateSettings(ctx, localapi.Settings{DeviceDefaultQuotaBytes: ptr(uint64(2e9))}); err != nil {
		t.Fatal(err)
	}
	dev := w.newBox("laptop-a", deviceConfig)
	dv := enrolDeviceWith(t, box, dev, localapi.DeviceAddRequest{Name: "Laptop A"})
	if dv.QuotaBytes != 2e9 || !dv.HomeOnly || dv.AllFriends || dv.Destinations == nil || len(dv.Destinations) != 0 {
		t.Fatalf("the confirmed device: quota %d, home_only %v, all %v, destinations %v", dv.QuotaBytes, dv.HomeOnly, dv.AllFriends, dv.Destinations)
	}
	if b, ok := box.d.store.Get().BackupSet(dv.SetID); !ok || b.AllFriends || len(b.Destinations) != 0 {
		t.Fatalf("the device's set is not home only: %+v", b)
	}
	if _, err := box.api.UpdateSettings(ctx, localapi.Settings{DeviceDefaultQuotaBytes: ptr(uint64(0))}); err != nil {
		t.Fatal(err)
	}
	if v, _ := box.api.Device(ctx, dv.ID); v.QuotaBytes != 2e9 {
		t.Fatalf("changing the default changed the device's limit to %d", v.QuotaBytes)
	}
	// The device learns its limit from the box.
	st, err := box.d.controlDeviceStatus(dv.ID)
	if err != nil || st.QuotaBytes != 2e9 || st.StoreFull != "" {
		t.Fatalf("control status: %+v %v", st, err)
	}
	if !strings.Contains(eventsText(t, box), "home only") {
		t.Errorf("the confirm event does not say home only: %s", eventsText(t, box))
	}
}

// TestDeviceSetCeilingDaemon: more device sets than the box's own set
// limit are fine; at 1024 a new device is refused with the ceiling's
// message, and a box set can still be made (contracts §25.4).
func TestDeviceSetCeilingDaemon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	box.stop()
	addSets := func(n int) {
		t.Helper()
		st, err := state.Open(box.cfg.DataDir, state.Options{})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.Update(func(s *state.State) error {
			if s.Recovery.HouseholdKey.IsZero() {
				hk, err := household.NewKey()
				if err != nil {
					return err
				}
				s.Recovery = state.Recovery{HouseholdKey: hk.Secret(), CreatedAt: now}
			}
			_, have := s.CountSets()
			for i := range n {
				id := fmt.Sprintf("%032x", 0xd0000+have+i)
				s.Sets = append(s.Sets, state.BackupSet{ID: id, Label: "Old laptop " + id[26:], Source: state.SetSourceDevice,
					Schedule: state.Schedule{Interval: 24 * time.Hour, At: "03:00"}, Retention: state.DefaultRetention(), CreatedAt: now})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	addSets(state.MaxSets + 6) // 70 device sets: more than the old cap and MaxSets
	box.start()
	if _, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "Laptop 71"}); err != nil {
		t.Fatalf("a device beyond 32 and MaxSets device sets: %v", err)
	}
	if _, err := box.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Box files"), Sources: &[]string{t.TempDir()}}); err != nil {
		t.Fatalf("a box set next to 70 device sets: %v", err)
	}
	box.stop()
	addSets(state.MaxDeviceSets - state.MaxSets - 6)
	box.start()
	_, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "Laptop 1025"})
	if err == nil || !strings.Contains(err.Error(), "1024") {
		t.Fatalf("the 1025th device set: %v", err)
	}
}

// TestRVTokenBucket: the shared pacing of device links' rendezvous
// requests (contracts §25.4): a burst passes at once, then one request
// per 1/rate.
func TestRVTokenBucket(t *testing.T) {
	t.Parallel()
	if deviceRVRate != 2 || deviceRVBurst != 20 {
		t.Fatalf("pacing %v/s, burst %d; contracts §25.4 say 2/s, burst 20", float64(deviceRVRate), deviceRVBurst)
	}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	b := newTokenBucket(deviceRVRate, deviceRVBurst)
	b.now = func() time.Time { return now }
	b.last = now
	for i := range deviceRVBurst {
		if w := b.reserve(); w != 0 {
			t.Fatalf("request %d of the burst waits %v", i+1, w)
		}
	}
	if w := b.reserve(); w != 500*time.Millisecond {
		t.Fatalf("after the burst: %v, want 500ms", w)
	}
	if w := b.reserve(); w != time.Second {
		t.Fatalf("the next one: %v, want 1s", w)
	}
	now = now.Add(time.Hour) // a quiet hour refills the burst, no more
	for i := range deviceRVBurst {
		if w := b.reserve(); w != 0 {
			t.Fatalf("after a quiet hour, request %d waits %v", i+1, w)
		}
	}
	if w := b.reserve(); w <= 0 {
		t.Fatal("the bucket kept more than the burst")
	}
	// Wait honours the context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Wait(ctx); err == nil {
		t.Fatal("Wait with a cancelled context")
	}
}

// TestDeviceWebAddrRules: a device's web UI listens on loopback unless
// --web-allow-remote; the flag is refused on a box (contracts §25.1.1).
func TestDeviceWebAddrRules(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		device bool
		addr   string
		remote bool
		ok     bool
	}{
		{true, "", false, true},
		{true, "off", false, true},
		{true, "127.0.0.1:0", false, true},
		{true, "[::1]:8420", false, true},
		{true, ":8420", false, false},
		{true, "192.168.1.5:8420", false, false},
		{true, ":8420", true, true},
		{false, ":8420", false, true},
		{false, ":8420", true, false},
		{false, "", true, false},
	} {
		err := checkDeviceWebAddr(Config{WebAddr: c.addr, WebAllowRemote: c.remote}, c.device)
		if (err == nil) != c.ok {
			t.Errorf("device %v, --web %q, allow remote %v: %v", c.device, c.addr, c.remote, err)
		}
	}
	// New refuses at start.
	for _, c := range []struct {
		mode, addr string
		remote     bool
	}{{state.RoleDevice, "0.0.0.0:0", false}, {state.RoleBox, "", true}} {
		_, err := New(Config{DataDir: t.TempDir(), SocketPath: filepath.Join(t.TempDir(), "s.sock"), Mode: c.mode,
			WebAddr: c.addr, WebAllowRemote: c.remote, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err == nil {
			t.Errorf("New with mode %s, --web %q, allow remote %v started", c.mode, c.addr, c.remote)
		}
	}
}

// TestDeviceWebListenSetting: PUT /v1/settings refuses a device's
// non-loopback listen address (contracts §25.1.1); GET /v1/web says
// plain HTTP.
func TestDeviceWebListenSetting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", func(c *Config) {
		deviceConfig(c)
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
	})
	for _, bad := range []string{":8420", "0.0.0.0:8420", "192.168.1.5:8420"} {
		_, err := dev.api.UpdateSettings(ctx, localapi.Settings{Web: &localapi.WebSettings{Listen: ptr(bad)}})
		if err == nil || !strings.Contains(err.Error(), "on this computer only") {
			t.Errorf("listen %q on a device: %v", bad, err)
		}
	}
	if _, err := dev.api.UpdateSettings(ctx, localapi.Settings{Web: &localapi.WebSettings{Listen: ptr("127.0.0.1:9000")}}); err != nil {
		t.Errorf("a loopback listen address: %v", err)
	}
	var ws localapi.WebStatus
	waitFor(t, 10*time.Second, "the device's UI listens", func() bool {
		var err error
		ws, err = dev.api.Web(ctx)
		return err == nil && len(ws.URLs) > 0
	})
	if ws.Scheme != "http" || ws.CertSHA256 != "" || ws.AllowRemote || !strings.HasPrefix(ws.URLs[0], "http://127.0.0.1:") {
		t.Fatalf("the device's web status: %+v", ws)
	}
}

// TestDeviceWebAllowRemote: a device started with --web-allow-remote on
// a non-loopback address serves HTTPS, as a box does, and says so
// (contracts §25.1.1).
func TestDeviceWebAllowRemote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", func(c *Config) {
		deviceConfig(c)
		c.WebUI = true
		c.WebAddr = "0.0.0.0:0"
		c.WebAllowRemote = true
	})
	var ws localapi.WebStatus
	waitFor(t, 10*time.Second, "the device's UI listens", func() bool {
		var err error
		ws, err = dev.api.Web(ctx)
		return err == nil && len(ws.URLs) > 0
	})
	if ws.Scheme != "https" || ws.CertSHA256 == "" || !ws.AllowRemote || !strings.HasPrefix(ws.URLs[0], "https://") {
		t.Fatalf("a forced remote device's web status: %+v", ws)
	}
	if ev := eventsText(t, dev); !strings.Contains(ev, "reachable from the network") {
		t.Errorf("no event about the remote web UI: %s", ev)
	}
}

// TestDeviceWebAllowRemoteOnLoopback: --web-allow-remote with a loopback
// address serves plain HTTP on this computer only, and GET /v1/web does
// not claim the UI is reachable from the network (allow_remote reports
// what is served, contracts §25.1.1).
func TestDeviceWebAllowRemoteOnLoopback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", func(c *Config) {
		deviceConfig(c)
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
		c.WebAllowRemote = true
	})
	var ws localapi.WebStatus
	waitFor(t, 10*time.Second, "the device's UI listens", func() bool {
		var err error
		ws, err = dev.api.Web(ctx)
		return err == nil && len(ws.URLs) > 0
	})
	if ws.Scheme != "http" || ws.AllowRemote || !strings.HasPrefix(ws.URLs[0], "http://127.0.0.1:") {
		t.Fatalf("a device with --web-allow-remote on loopback: %+v", ws)
	}
	if ev := eventsText(t, dev); strings.Contains(ev, "reachable from the network") {
		t.Errorf("an event says the loopback UI is reachable from the network: %s", ev)
	}
}

// TestDeviceScheduleWindowAPI: a device's window may be up to 12 hours
// and less than the interval (contracts §25.5).
func TestDeviceScheduleWindowAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", deviceConfig)
	set := func(interval, jitter int64, at string) error {
		_, err := dev.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{
			Schedule: &localapi.SetScheduleRequest{IntervalS: &interval, At: &at, JitterS: &jitter}})
		return err
	}
	if err := set(86400, 12*3600, "18:00"); err != nil {
		t.Fatalf("a 12 h window: %v", err)
	}
	if sc := dev.d.store.Get().Device.Schedule; sc.Jitter != 12*time.Hour || sc.At != "18:00" {
		t.Fatalf("stored schedule %+v", sc)
	}
	for _, c := range []struct {
		interval, jitter int64
	}{{86400, 12*3600 + 60}, {6 * 3600, 6 * 3600}, {86400, -1}} {
		if err := set(c.interval, c.jitter, "18:00"); err == nil {
			t.Errorf("interval %d, window %d accepted", c.interval, c.jitter)
		}
	}
}

// windowOffset is how long after the slot at "22:00" (local time) t is:
// the slot of t's evening, or of the evening before when t is earlier
// than 22:00.
func windowOffset(t time.Time) time.Duration {
	lt := t.In(time.Local)
	slot := time.Date(lt.Year(), lt.Month(), lt.Day(), 22, 0, 0, 0, time.Local)
	if slot.After(lt) {
		slot = slot.AddDate(0, 0, -1)
	}
	return lt.Sub(slot)
}

// TestDeviceScheduleWindowDraws: the device's runs are drawn within its
// configured window, not the default hour (contracts §25.5). With a
// window from 22:00 to 01:30 every scheduled run over two months falls
// in it, and some fall after 23:00, which the old one-hour window never
// gives. The device's runner and its next_run_at both schedule through
// deviceSchedule. May and June have no daylight saving change in either
// hemisphere.
func TestDeviceScheduleWindowDraws(t *testing.T) {
	t.Parallel()
	const window = 3*time.Hour + 30*time.Minute
	cfg := &state.DeviceConfig{Schedule: state.Schedule{Interval: 24 * time.Hour, At: "22:00", Jitter: window}}
	start := time.Date(2026, 5, 1, 12, 0, 0, 0, time.Local)
	l := &state.DeviceLink{FirstConnectedAt: start.Add(-48 * time.Hour)}
	late := 0
	for _, id := range []string{"device-key-1", "device-key-2", "device-key-3"} {
		for day := range 60 {
			now := start.AddDate(0, 0, day)
			next := scheduledRun(deviceSchedule(id, cfg, l), now)
			if off := windowOffset(next); !next.After(now) || off < 0 || off >= window {
				t.Fatalf("%s at %s: next run %s is outside 22:00-01:30", id, now, next.In(time.Local))
			} else if off > time.Hour {
				late++
			}
		}
	}
	if late == 0 {
		t.Fatal("no run after 23:00 in 180 draws: the configured window is not used")
	}
}

// TestDeviceNextRunInWindow: an enrolled device with folders reports its
// next run inside the window it was given (contracts §25.5).
func TestDeviceNextRunInWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	enrolDevice(t, box, dev, "Laptop A")
	interval, jitter, at := int64(86400), int64(3*3600+1800), "22:00"
	src := []string{sourceDir(t, "notes")}
	self, err := dev.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &src,
		Schedule: &localapi.SetScheduleRequest{IntervalS: &interval, At: &at, JitterS: &jitter}})
	if err != nil {
		t.Fatal(err)
	}
	next := self.Run.NextRunAt
	if next.IsZero() || windowOffset(next) >= time.Duration(jitter)*time.Second {
		t.Fatalf("next run %s is not within 22:00-01:30", next.In(time.Local))
	}
}

// TestBoxFullText: what the laptop says when the box refused its upload
// (contracts §25.2).
func TestBoxFullText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		why         string
		quota, used uint64
		want        string
	}{
		{control.StoreFullQuota, 50e9, 49.9e9, "Box A has no more space for this laptop: its storage limit there is 50 GB and 49.9 GB is used. Ask Box A's owner to raise it."},
		{control.StoreFullQuota, 100e3, 8500, "Box A has no more space for this laptop: its storage limit there is 100 KB and 8.5 KB is used. Ask Box A's owner to raise it."},
		{control.StoreFullCap, 0, 1e9, "Box A's space for laptops is full. Ask Box A's owner to make room or raise the limit."},
		{"", 0, 0, "Box A has no more space for this laptop. Ask Box A's owner to make room."},
	} {
		if got := boxFullText("Box A", c.why, c.quota, c.used); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.why, got, c.want)
		}
	}
}
