package daemon

// Device codes like invites (contracts §29): a code's life, the device
// that joins as soon as it answers, a box that reads the answer later or
// after a restart, and the device's own wait.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/rendezvous"
	"github.com/bwf/bwf/internal/state"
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
		if code != http.StatusBadRequest || !strings.Contains(out, "a device code lasts from 600 seconds (10 minutes) to 86400 seconds (24 hours)") {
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
		return hasEvent(t, box, "laptop-a ("+dv.OS+"/"+dv.Arch+") joined this box with its device code. Its backups go to the set laptop-a (home only).") &&
			hasEvent(t, box, `Not yours? Remove it: bwf device revoke "laptop-a"`)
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
		t.Errorf("device link ends %v, want %v", de.ExpiresAt, want)
	}
	if pe, ok := box.d.store.Get().PendingEnrolmentByID(en.ID); !ok || !pe.ExpiresAt.Equal(en.ExpiresAt) {
		t.Fatalf("the stopped box's pending enrolment: %+v %v", pe, ok)
	}
	dev.stop()
	dev.start()
	if s, err := dev.api.EnrolStatus(ctx); err != nil || s.State != state.LinkWaitingBox || !s.ExpiresAt.Equal(de.ExpiresAt) || s.Words != de.Words {
		t.Fatalf("device after a restart: %+v %v", s, err)
	}
	box.start()
	var done localapi.Enrolment
	waitFor(t, 30*time.Second, "the box reads the answer", func() bool {
		var err error
		done, err = box.api.Enrolment(ctx, en.ID)
		return err == nil && done.State == localapi.EnrolDone
	})
	if done.Words != de.Words {
		t.Errorf("words: box %q, device %q", done.Words, de.Words)
	}
	waitFor(t, 30*time.Second, "the device link is active", func() bool {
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
	waitFor(t, 20*time.Second, "the box deletes the mailbox", func() bool {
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
		t.Fatalf("the device stopped waiting before EnrolWait: %+v %v", s, err)
	}
	dclk.shift(DefaultTiming().EnrolWait - MaxEnrolCode)
	waitFor(t, 10*time.Second, "the device gives up", func() bool {
		return dev.d.store.Get().DeviceLink == nil
	})
	if !hasEvent(t, dev, "This device could not connect to Home; ask the box for a new code and enter it here.") {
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
	want := "laptop-a (" + dv.OS + "/" + dv.Arch + ") joined this box on " + fmtDate(dv.EnrolledAt) + `. Not yours? Remove it: bwf device revoke "laptop-a"`
	if dv.JoinNotice != want {
		t.Fatalf("notice %q, want %q", dv.JoinNotice, want)
	}
	st := box.status()
	if len(st.Devices) != 1 || st.Devices[0].JoinNotice != want {
		t.Errorf("status devices %+v", st.Devices)
	}
	by, ids, _ := doctorChecks(t, box)
	c := by[localapi.DoctorDevices]
	if c.Status != localapi.DoctorWarn || !strings.Contains(c.Message, "laptop-a") || !c.At.Equal(dv.EnrolledAt) ||
		!strings.Contains(c.Fix, `bwf device revoke "laptop-a"`) || !strings.Contains(c.Fix, `bwf device dismiss "laptop-a"`) {
		t.Errorf("doctor devices %+v (%v)", c, ids)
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
	if !hasEvent(t, box, "The notice that laptop-a joined this box was dismissed.") {
		t.Error("no event")
	}
}
