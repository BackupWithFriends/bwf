package daemon

// Device codes that wait (contracts §29): a code's life, the box's
// confirm window after the device answers, the device's own wait, and a
// restart in the middle.

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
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
	if d.EnrolCode != 24*time.Hour || d.EnrolConfirm != time.Hour {
		t.Fatalf("EnrolCode %v, EnrolConfirm %v; want 24h and 1h", d.EnrolCode, d.EnrolConfirm)
	}
	// A code never outlives its mailbox at the rendezvous.
	if MaxEnrolCode != rendezvous.MailboxTTL || localapi.MaxCodeLife != rendezvous.MailboxTTL {
		t.Fatalf("MaxEnrolCode %v, mailbox %v", MaxEnrolCode, rendezvous.MailboxTTL)
	}
	// The device waits at least as long as the box may confirm: the
	// longest code, answered at its last moment, plus the confirm window.
	for _, tm := range []Timing{d, FastTiming()} {
		if tm.EnrolWait < MaxEnrolCode+tm.EnrolConfirm {
			t.Fatalf("EnrolWait %v < %v + %v", tm.EnrolWait, MaxEnrolCode, tm.EnrolConfirm)
		}
	}
}

func TestConfirmUntil(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	code := t0.Add(24 * time.Hour)
	for _, c := range []struct {
		answered time.Time
		want     time.Time
	}{
		{t0.Add(5 * time.Minute), code},                      // early: the code's own expiry
		{code.Add(-time.Hour), code},                         // exactly an hour left
		{code.Add(-time.Minute), code.Add(59 * time.Minute)}, // near expiry: still an hour
		{code.Add(-time.Second), code.Add(time.Hour - time.Second)},
	} {
		if got := confirmUntil(code, c.answered, time.Hour); !got.Equal(c.want) {
			t.Errorf("answered %v: until %v, want %v", c.answered, got, c.want)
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

// TestConfirmWindowNearExpiry: a device that answers a minute before the
// code expires still leaves the box an hour; the box can confirm after
// the code's expiry, and the device's link outlives the box's window.
// Both sides keep the enrolment and its expiry across a restart, then
// finish it.
func TestConfirmWindowNearExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	bclk, dclk := &shiftClock{}, &shiftClock{}
	box := w.newBox("Home", func(c *Config) { deviceBoxConfig(c); c.Now = bclk.now })
	dev := w.newBox("laptop-a", func(c *Config) { deviceConfig(c); c.Now = dclk.now })
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-a", ExpiresSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	bclk.shift(9 * time.Minute) // a minute before the code expires
	de, err := dev.api.Enrol(ctx, en.Code)
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	if want := de.CreatedAt.Add(DefaultTiming().EnrolWait); !de.ExpiresAt.Equal(want) {
		t.Errorf("device link expires %v, want %v", de.ExpiresAt, want)
	}
	var cand localapi.Enrolment
	waitFor(t, 20*time.Second, "the box sees the answer", func() bool {
		cand, err = box.api.Enrolment(ctx, en.ID)
		return err == nil && cand.State == localapi.EnrolConfirmNeeded
	})
	if want := cand.ReceivedAt.Add(time.Hour); !cand.ExpiresAt.Equal(want) {
		t.Fatalf("confirm window ends %v, want an hour after the answer, %v", cand.ExpiresAt, want)
	}
	waitFor(t, 10*time.Second, "the answer's event", func() bool {
		return hasEvent(t, box, `A device answered the code for laptop-a. Compare the six words on both screens and confirm on this box until `) &&
			hasEvent(t, box, `bwf device confirm "laptop-a", or Devices in the web UI.`)
	})
	if de, err = dev.api.EnrolConfirm(ctx, de.BoxPublicKey); err != nil || de.State != state.LinkWaitingBox {
		t.Fatalf("device confirm: %+v %v", de, err)
	}
	linkEnd := de.ExpiresAt
	if linkEnd.Before(cand.ExpiresAt) {
		t.Fatalf("the device gives up at %v, before the box's window ends at %v", linkEnd, cand.ExpiresAt)
	}

	// Both restart; the enrolment and its times stay.
	box.stop()
	box.start()
	dev.stop()
	dev.start()
	after, err := box.api.Enrolment(ctx, en.ID)
	if err != nil || after.State != localapi.EnrolConfirmNeeded || !after.ExpiresAt.Equal(cand.ExpiresAt) {
		t.Fatalf("after a restart: %+v %v (was until %v)", after, err, cand.ExpiresAt)
	}
	if s, err := dev.api.EnrolStatus(ctx); err != nil || s.State != state.LinkWaitingBox || !s.ExpiresAt.Equal(linkEnd) {
		t.Fatalf("device after a restart: %+v %v", s, err)
	}

	// Past the code's own expiry, inside the hour: the box confirms.
	bclk.shift(30 * time.Minute)
	dv, err := box.api.ConfirmEnrolment(ctx, en.ID, cand.PublicKey)
	if err != nil {
		t.Fatalf("box confirm after the code's expiry: %v", err)
	}
	waitFor(t, 30*time.Second, "the device link is active", func() bool {
		s, err := dev.api.EnrolStatus(ctx)
		return err == nil && s.State == state.LinkActive
	})
	if dv.Name != "laptop-a" {
		t.Errorf("device %+v", dv)
	}
}

// TestConfirmWindowEnds: past the window the candidate expires and the
// box refuses to confirm.
func TestConfirmWindowEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	bclk := &shiftClock{}
	box := w.newBox("Home", func(c *Config) { deviceBoxConfig(c); c.Now = bclk.now })
	dev := w.newBox("laptop-a", deviceConfig)
	_, en := pendingDevice(t, box, dev, "laptop-a", true)
	var cand localapi.Enrolment
	var err error
	waitFor(t, 20*time.Second, "the box sees the answer", func() bool {
		cand, err = box.api.Enrolment(ctx, en.ID)
		return err == nil && cand.State == localapi.EnrolConfirmNeeded
	})
	// A 24 hour code answered at once: the box may confirm until the
	// code's own expiry.
	if !cand.ExpiresAt.Equal(en.ExpiresAt) {
		t.Fatalf("window %v, want the code's expiry %v", cand.ExpiresAt, en.ExpiresAt)
	}
	bclk.shift(24*time.Hour + time.Second)
	if _, err := box.api.ConfirmEnrolment(ctx, en.ID, cand.PublicKey); err == nil {
		t.Fatal("confirmed after the window")
	}
	if e, err := box.api.Enrolment(ctx, en.ID); err != nil || e.State != localapi.EnrolExpired {
		t.Fatalf("after the window: %+v %v", e, err)
	}
}

// TestDeviceWaitsForTheBox: the device's pending link stays until
// EnrolWait after its answer, longer than any box window, then ends with
// an event.
func TestDeviceWaitsForTheBox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	dclk := &shiftClock{}
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", func(c *Config) { deviceConfig(c); c.Now = dclk.now })
	de, _ := pendingDevice(t, box, dev, "laptop-a", true)
	dclk.shift(MaxEnrolCode + time.Hour) // the box's longest window has just ended
	time.Sleep(1500 * time.Millisecond)  // a sweep tick
	if s, err := dev.api.EnrolStatus(ctx); err != nil || s.State != state.LinkWaitingBox {
		t.Fatalf("the device stopped waiting at %v: %+v %v", MaxEnrolCode+time.Hour, s, err)
	}
	dclk.shift(DefaultTiming().EnrolWait - MaxEnrolCode - time.Hour)
	waitFor(t, 10*time.Second, "the device gives up", func() bool {
		return dev.d.store.Get().DeviceLink == nil
	})
	if !hasEvent(t, dev, "Home did not confirm this device in time; make a new code on the box.") {
		t.Error("no event")
	}
	_ = de
}
