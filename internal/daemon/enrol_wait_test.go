package daemon

// Device codes like invites (contracts §29): a code's life, the device
// that joins as soon as it answers, a box that reads the answer later or
// after a restart, and the device's own wait.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
)

// shiftClock is the real clock moved by an offset the test sets.
type shiftClock struct{ off atomic.Int64 }

func (c *shiftClock) now() time.Time         { return time.Now().Add(time.Duration(c.off.Load())) }
func (c *shiftClock) shift(by time.Duration) { c.off.Add(int64(by)) }

func TestEnrolTimingDefaults(t *testing.T) {
	t.Parallel()
	d := DefaultTiming()
	if d.EnrolCode != 24*time.Hour || d.EnrolPost != time.Hour {
		t.Fatalf("EnrolCode %v, EnrolPost %v; want 24h and 1h", d.EnrolCode, d.EnrolPost)
	}
	// A code never outlives its mailbox at the rendezvous.
	if MaxEnrolCode != rendezvous.MailboxTTL || localapi.MaxCodeLife != rendezvous.MailboxTTL {
		t.Fatalf("MaxEnrolCode %v, mailbox %v", MaxEnrolCode, rendezvous.MailboxTTL)
	}
	// The device waits longer than any code lives: a box that was offline
	// reads the answer until the code expires.
	for _, tm := range []Timing{d, FastTiming()} {
		if tm.EnrolWait <= MaxEnrolCode {
			t.Fatalf("EnrolWait %v <= %v", tm.EnrolWait, MaxEnrolCode)
		}
	}
}

// TestAddDeviceExpires: expires_seconds sets the code's life within 10
// minutes and 24 hours; without it the code lasts 24 hours.
func TestAddDeviceExpires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", func(c *Config) {
		deviceBoxConfig(c)
		c.Timing.EnrolCode = 0 // the production default
	})
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-a"})
	if err != nil {
		t.Fatal(err)
	}
	if life := en.ExpiresAt.Sub(en.CreatedAt); life != 24*time.Hour {
		t.Errorf("default life %v", life)
	}
	if !strings.HasPrefix(en.Code, "bwfdev1:") {
		t.Errorf("code %q", en.Code)
	}
	en, err = box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-b", ExpiresSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if life := en.ExpiresAt.Sub(en.CreatedAt); life != time.Hour {
		t.Errorf("expires_seconds 3600: life %v", life)
	}
	for _, body := range []string{
		`{"name":"laptop-c","expires_seconds":599}`,
		`{"name":"laptop-c","expires_seconds":86401}`,
		`{"name":"laptop-c","expires_seconds":-5}`,
	} {
		code, out := box.rawCall(http.MethodPost, "/v1/devices", body)
		if code != http.StatusBadRequest || !strings.Contains(out, "a connection code lasts from 600 seconds (10 minutes) to 86400 seconds (24 hours)") {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	for _, body := range []string{`{"name":"laptop-c","expires_seconds":600}`, `{"name":"laptop-d","expires_seconds":86400}`} {
		if code, out := box.rawCall(http.MethodPost, "/v1/devices", body); code != http.StatusOK {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
}

// TestDeviceJoinsAtOnce: the box enrols the device when its answer
// arrives, with no confirmation on either side, and says so in an event
// that tells how to remove it.
func TestDeviceJoinsAtOnce(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	dv := enrolDevice(t, box, dev, "laptop-a")
	waitFor(t, 10*time.Second, "the join event", func() bool {
		return hasEvent(t, box, "laptop-a ("+dv.OS+"/"+dv.Arch+") joined this server with its connection code. Its backups go to the set laptop-a (home only).") &&
			hasEvent(t, box, `Not yours? Remove it: bwf client revoke "laptop-a"`)
	})
}

// TestBoxOfflineJoinsLater: a device answers while its box is stopped;
// both restart; the box reads the answer when it runs again and the
// device connects. The device's link and its end, and the box's pending
// enrolment and its expiry, survive the restarts.
func TestBoxOfflineJoinsLater(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	de, en := pendingDevice(t, box, dev, "laptop-a")
	if want := de.CreatedAt.Add(DefaultTiming().EnrolWait); !de.ExpiresAt.Equal(want) {
		t.Errorf("client link ends %v, want %v", de.ExpiresAt, want)
	}
	if pe, ok := box.d.store.Get().PendingEnrolmentByID(en.ID); !ok || !pe.ExpiresAt.Equal(en.ExpiresAt) {
		t.Fatalf("the stopped server's pending connection: %+v %v", pe, ok)
	}
	dev.stop()
	dev.start()
	if s, err := dev.api.EnrolStatus(ctx); err != nil || s.State != state.LinkWaitingBox || !s.ExpiresAt.Equal(de.ExpiresAt) || s.Words != de.Words {
		t.Fatalf("client after a restart: %+v %v", s, err)
	}
	box.start()
	var done localapi.Enrolment
	waitFor(t, 30*time.Second, "the server reads the answer", func() bool {
		var err error
		done, err = box.api.Enrolment(ctx, en.ID)
		return err == nil && done.State == localapi.EnrolDone
	})
	if done.Words != de.Words {
		t.Errorf("words: server %q, client %q", done.Words, de.Words)
	}
	waitFor(t, 30*time.Second, "the client link is active", func() bool {
		s, err := dev.api.EnrolStatus(ctx)
		return err == nil && s.State == state.LinkActive
	})
}

// TestCodeExpiresUnused: a code nobody used expires; then the device's
// enrol fails.
func TestCodeExpiresUnused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	bclk := &shiftClock{}
	box := w.newBox("Home", func(c *Config) { deviceBoxConfig(c); c.Now = bclk.now })
	dev := w.newBox("laptop-a", deviceConfig)
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-a", ExpiresSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	bclk.shift(10*time.Minute + time.Second)
	waitFor(t, 70*time.Second, "the code expires", func() bool {
		e, err := box.api.Enrolment(ctx, en.ID)
		return err == nil && e.State == localapi.EnrolExpired
	})
	code, err := pairing.ParseDeviceCode(en.Code)
	if err != nil {
		t.Fatal(err)
	}
	mb, _ := pairing.DeriveEnrolKeys(pairing.DeriveEnrolRoot(code.Secret))
	rv, err := box.d.clientFor(w.rvAddr)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "the server deletes the mailbox", func() bool {
		_, err := rv.GetMailbox(ctx, mb, rendezvous.SlotA, 0)
		return errors.Is(err, rendezvous.ErrGone)
	})
	if _, err := dev.api.Enrol(ctx, en.Code); err == nil {
		t.Fatal("an expired code was used")
	}
	if l := dev.d.store.Get().DeviceLink; l != nil {
		t.Fatalf("link %+v", l)
	}
}

// TestDeviceWaitsForTheBox: the device's link waits EnrolWait after its
// answer, longer than any code lives, then ends with an event.
func TestDeviceWaitsForTheBox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dclk := &shiftClock{}
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", func(c *Config) { deviceConfig(c); c.Now = dclk.now })
	pendingDevice(t, box, dev, "laptop-a")
	dclk.shift(MaxEnrolCode + time.Minute) // past the longest code
	time.Sleep(1500 * time.Millisecond)    // a sweep tick
	if s, err := dev.api.EnrolStatus(ctx); err != nil || s.State != state.LinkWaitingBox {
		t.Fatalf("the client stopped waiting before EnrolWait: %+v %v", s, err)
	}
	dclk.shift(DefaultTiming().EnrolWait - MaxEnrolCode)
	waitFor(t, 10*time.Second, "the client gives up", func() bool {
		return dev.d.store.Get().DeviceLink == nil
	})
	if !hasEvent(t, dev, "This computer could not connect to Home; ask the server for a new code and enter it here.") {
		t.Error("no event")
	}
}

// TestJoinNotice: a device that joined carries a notice in the box's
// status, its view and bwf doctor until the owner dismisses it (contracts
// §29).
func TestJoinNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	dv := enrolDevice(t, box, dev, "laptop-a")
	want := "laptop-a (" + dv.OS + "/" + dv.Arch + ") connected on " + fmtDate(dv.EnrolledAt) + `. Not yours? Remove it: bwf client revoke "laptop-a"`
	if dv.JoinNotice != want {
		t.Fatalf("notice %q, want %q", dv.JoinNotice, want)
	}
	st := box.status()
	if len(st.Devices) != 1 || st.Devices[0].JoinNotice != want {
		t.Errorf("status clients %+v", st.Devices)
	}
	by, ids, _ := doctorChecks(t, box)
	c := by[localapi.DoctorDevices]
	if c.Status != localapi.DoctorWarn || !strings.Contains(c.Message, "laptop-a") || !c.At.Equal(dv.EnrolledAt) ||
		!strings.Contains(c.Fix, `bwf client revoke "laptop-a"`) || !strings.Contains(c.Fix, `bwf client dismiss "laptop-a"`) {
		t.Errorf("doctor clients %+v (%v)", c, ids)
	}
	after, err := box.api.UpdateDevice(ctx, dv.ID, localapi.DeviceUpdate{DismissJoinNotice: true})
	if err != nil || after.JoinNotice != "" {
		t.Fatalf("dismiss: %+v %v", after, err)
	}
	if d, _ := box.d.store.Get().DeviceByID(dv.ID); d == nil || d.JoinNoticeDismissedAt.IsZero() {
		t.Error("not stored")
	}
	if by, _, _ := doctorChecks(t, box); by[localapi.DoctorDevices].ID != "" {
		t.Errorf("doctor still warns: %+v", by[localapi.DoctorDevices])
	}
	if !hasEvent(t, box, "The notice that laptop-a joined this server was dismissed.") {
		t.Error("no event")
	}
}

// reattachDevice enrols "laptop-a" on box with dev1, revokes it, and
// enrols dev2 with a code that continues its set (contracts §29.12). It
// returns the new device and the set's id.
func reattachDevice(t *testing.T, box, dev1, dev2 *testBox) (localapi.Device, string) {
	t.Helper()
	ctx := context.Background()
	old := enrolDevice(t, box, dev1, "laptop-a")
	if os.Getenv("BWF_RESTIC") != "" {
		// A history to continue.
		if _, err := dev1.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &[]string{sourceDir(t, "old")}}); err != nil {
			t.Fatal(err)
		}
		if run := deviceBackup(t, dev1, 0); run.Result != state.RunResultOK {
			t.Fatalf("old client's backup %+v", run)
		}
	}
	// An ordinary device needs no confirmation.
	if old.ConfirmNeeded || !old.ConfirmBy.IsZero() || old.ContinuesSet != "" {
		t.Fatalf("ordinary client %+v", old)
	}
	if code, body := box.rawCall(http.MethodPost, "/v1/devices/"+old.ID+"/confirm", `{"words_match":true}`); code != http.StatusConflict {
		t.Fatalf("confirming an ordinary client: %d %s", code, body)
	}
	if _, err := box.api.RevokeDevice(ctx, old.ID, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	dv := enrolDeviceWith(t, box, dev2, localapi.DeviceAddRequest{Name: "laptop-a", Set: old.SetID})
	if dv.SetID != old.SetID || !dv.ConfirmNeeded || dv.ContinuesSet != "laptop-a" ||
		!strings.Contains(dv.JoinNotice, "It waits for your confirmation") || !dv.ConfirmBy.Equal(dv.EnrolledAt.AddDate(0, 0, 7)) ||
		dv.Words == "" || !strings.Contains(dv.JoinNotice, "its six words are "+dv.Words) {
		t.Fatalf("reattached client %+v", dv)
	}
	return dv, old.SetID
}

// awaiting reports whether dev shows that its box has not confirmed it.
func awaiting(t *testing.T, dev *testBox) bool {
	t.Helper()
	self, err := dev.api.DeviceSelf(context.Background())
	if err != nil {
		return false
	}
	for _, w := range self.Warnings {
		if w.Code == "box_confirm" && strings.HasPrefix(w.Message, "Waiting for Home to confirm this computer.") {
			return self.Link.AwaitingConfirm
		}
	}
	return false
}

// TestReattachNeedsConfirm: a code that continues an earlier set joins,
// but the device gets no session (so not the set's password) until the
// owner confirms; across restarts too. Ordinary devices need no
// confirmation (contracts §29.12).
func TestReattachNeedsConfirm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev1 := w.newBox("laptop-old", deviceConfig)
	dev2 := w.newBox("laptop-new", deviceConfig)
	dv, _ := reattachDevice(t, box, dev1, dev2)
	waitFor(t, 30*time.Second, "the client says it waits", func() bool { return awaiting(t, dev2) })
	if _, err := dev2.d.openSession(ctx, control.DeviceSessionBackup, false); !errors.Is(err, errAwaitingConfirm) {
		t.Fatalf("a session before the confirmation: %v", err)
	}
	if !hasEvent(t, box, `It gets nothing from that set until you confirm it: bwf client confirm "laptop-a"`) {
		t.Error("no join event")
	}
	// Nothing about the set's history either, and the notice stays.
	if s, err := box.d.controlDeviceStatus(dv.ID); err != nil || s.Snapshots != 0 || s.SizeBytes != 0 || len(s.Copies) != 0 {
		t.Errorf("status before the confirmation: %+v %v", s, err)
	}
	if code, body := box.rawCall(http.MethodPut, "/v1/devices/"+dv.ID, `{"dismiss_join_notice":true}`); code != http.StatusConflict {
		t.Errorf("dismissing a waiting client: %d %s", code, body)
	}
	by, _, _ := doctorChecks(t, box)
	if c := by[localapi.DoctorDevices]; c.Status != localapi.DoctorTodo || !strings.Contains(c.Fix, `bwf client confirm "laptop-a"`) {
		t.Errorf("doctor %+v", c)
	}

	// Restarts keep the waiting state on both sides.
	box.stop()
	dev2.stop()
	box.start()
	dev2.start()
	if d, _ := box.d.store.Get().DeviceByID(dv.ID); d == nil || !d.ConfirmNeeded {
		t.Fatalf("after a restart: %+v", d)
	}
	waitFor(t, 60*time.Second, "the client says it waits after a restart", func() bool { return awaiting(t, dev2) })

	// A backup asked for now waits; nothing is recorded as failed.
	if _, err := dev2.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &[]string{sourceDir(t, "new")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := dev2.api.DeviceRunNow(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "the run waits", func() bool {
		self, err := dev2.api.DeviceSelf(ctx)
		return err == nil && self.Run.State == localapi.DeviceRunWaiting
	})
	if h, err := dev2.api.DeviceHistory(ctx); err != nil || len(h.Runs) != 0 {
		t.Fatalf("history before the confirmation: %+v %v", h, err)
	}

	// The confirmation needs words_match; then the waiting backup runs and
	// continues the set.
	if code, body := box.rawCall(http.MethodPost, "/v1/devices/"+dv.ID+"/confirm", `{"words_match":false}`); code != http.StatusBadRequest {
		t.Errorf("words_match false: %d %s", code, body)
	}
	after, err := box.api.ConfirmDevice(ctx, dv.ID)
	if err != nil || after.ConfirmNeeded || after.JoinNotice != "" {
		t.Fatalf("confirm: %+v %v", after, err)
	}
	waitFor(t, 30*time.Second, "the client learns it is confirmed", func() bool { return !awaiting(t, dev2) && !dev2.d.dev.awaiting.Load() })
	if os.Getenv("BWF_RESTIC") != "" {
		var h localapi.DeviceHistory
		waitFor(t, 90*time.Second, "the waiting backup runs", func() bool {
			h, err = dev2.api.DeviceHistory(ctx)
			return err == nil && len(h.Runs) == 1
		})
		if h.Runs[0].Result != state.RunResultOK {
			t.Fatalf("backup after the confirmation %+v", h.Runs[0])
		}
		waitFor(t, 30*time.Second, "the set has both backups", func() bool {
			bs, err := box.api.Set(ctx, dv.SetID)
			return err == nil && bs.Run.Snapshots == 2
		})
	}
	if !hasEvent(t, box, "laptop-a was confirmed. It continues the set laptop-a.") || !hasEvent(t, dev2, "Home confirmed this computer.") {
		t.Error("no confirm events")
	}
	// A second confirmation, like one of an ordinary device, is 409.
	if code, body := box.rawCall(http.MethodPost, "/v1/devices/"+dv.ID+"/confirm", `{"words_match":true}`); code != http.StatusConflict ||
		!strings.Contains(body, "needs no confirmation") {
		t.Errorf("again: %d %s", code, body)
	}
}

// TestReattachUnconfirmedRevoked: unconfirmed for 7 days, the device is
// revoked with an event; the set stays and can be continued again.
func TestReattachUnconfirmedRevoked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	bclk := &shiftClock{}
	box := w.newBox("Home", func(c *Config) { deviceBoxConfig(c); c.Now = bclk.now })
	dev1 := w.newBox("laptop-old", deviceConfig)
	dev2 := w.newBox("laptop-new", deviceConfig)
	dv, setID := reattachDevice(t, box, dev1, dev2)
	bclk.shift(7*24*time.Hour - time.Hour)
	time.Sleep(2 * time.Second)
	if _, ok := box.d.store.Get().DeviceByID(dv.ID); !ok {
		t.Fatal("revoked before 7 days")
	}
	bclk.shift(2 * time.Hour)
	waitFor(t, 20*time.Second, "the unconfirmed client is revoked", func() bool {
		_, ok := box.d.store.Get().DeviceByID(dv.ID)
		return !ok
	})
	// The event follows the removal (after the tunnel to the client is
	// stopped), so it is waited for too.
	waitFor(t, 20*time.Second, "the revocation event", func() bool {
		return hasEvent(t, box, "laptop-a was not confirmed within 7 days and was removed. The set laptop-a is unchanged")
	})
	b, ok := box.d.store.Get().BackupSet(setID)
	if !ok || b.DeviceID != "" {
		t.Fatalf("set %+v %v", b, ok)
	}
	if _, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-a", Set: setID}); err != nil {
		t.Errorf("the set cannot be continued again: %v", err)
	}
}

// TestReattachReject: the owner rejects a waiting device by revoking it;
// the device learns it and the set can be continued again.
func TestReattachReject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev1 := w.newBox("laptop-old", deviceConfig)
	dev2 := w.newBox("laptop-new", deviceConfig)
	dv, setID := reattachDevice(t, box, dev1, dev2)
	if _, err := box.api.RevokeDevice(ctx, dv.ID, "laptop-a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "the client learns it was rejected", func() bool {
		self, err := dev2.api.DeviceSelf(ctx)
		return err == nil && self.Link.State == state.LinkRevoked
	})
	if b, ok := box.d.store.Get().BackupSet(setID); !ok || b.DeviceID != "" {
		t.Fatalf("set %+v %v", b, ok)
	}
	if code, _ := box.rawCall(http.MethodPost, "/v1/devices/"+dv.ID+"/confirm", `{"words_match":true}`); code != http.StatusNotFound {
		t.Errorf("confirming a rejected client: %d", code)
	}
}
