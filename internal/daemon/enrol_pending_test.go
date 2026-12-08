package daemon

// Ending an enrolment in progress with one action (contracts §28.1.3).

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
)

// pendingDevice starts an enrolment on dev and returns the code's box
// side and the device's link view once the link waits for the box (or
// needs confirming, per toWaiting).
func pendingDevice(t *testing.T, box, dev *testBox, name string, toWaiting bool) (localapi.DeviceEnrolment, localapi.Enrolment) {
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
	waitFor(t, 20*time.Second, "the device's reply is posted", func() bool {
		l := dev.d.store.Get().DeviceLink
		return l != nil && l.Setup == nil
	})
	if toWaiting {
		if de, err = dev.api.EnrolConfirm(ctx, de.BoxPublicKey); err != nil || de.State != state.LinkWaitingBox {
			t.Fatalf("confirm: %+v %v", de, err)
		}
	}
	return de, en
}

func hasEvent(t *testing.T, b *testBox, text string) bool {
	t.Helper()
	el, err := b.api.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range el.Events {
		if strings.Contains(e.Message, text) {
			return true
		}
	}
	return false
}

func asAPIError(err error, target **localapi.APIError) bool { return errors.As(err, target) }

func TestForgetEndsPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	for _, c := range []struct {
		name      string
		toWaiting bool
		want      string
	}{{"laptop-a", false, state.LinkConfirmNeeded}, {"laptop-b", true, state.LinkWaitingBox}} {
		dev := w.newBox(c.name, deviceConfig)
		de, _ := pendingDevice(t, box, dev, c.name, c.toWaiting)
		if de.CreatedAt.IsZero() {
			t.Errorf("%s: created_at is empty", c.want)
		}
		if l := dev.d.store.Get().DeviceLink; l == nil || l.State != c.want {
			t.Fatalf("link %+v, want %s", l, c.want)
		}
		if err := dev.api.EnrolForget(ctx); err != nil {
			t.Fatalf("%s: forget: %v", c.want, err)
		}
		if l := dev.d.store.Get().DeviceLink; l != nil {
			t.Errorf("%s: the link stays: %+v", c.want, l)
		}
		if !hasEvent(t, dev, "The enrolment with Home was cancelled.") {
			t.Errorf("%s: no event", c.want)
		}
		if code, _ := dev.rawCall(http.MethodGet, "/v1/enrol", ""); code != http.StatusNotFound {
			t.Errorf("%s: status after forget = %d", c.want, code)
		}
	}
}

func TestForgetNoLink(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", deviceConfig)
	code, body := dev.rawCall(http.MethodPost, "/v1/enrol/forget", `{}`)
	if code != http.StatusConflict || !strings.Contains(body, "this device is not connected to a box; there is nothing to forget") {
		t.Errorf("forget without a link: %d %s", code, body)
	}
}

func TestEnrolReplacePending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	_, _ = pendingDevice(t, box, dev, "laptop-a", false)
	en2, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-c"})
	if err != nil {
		t.Fatal(err)
	}
	// Without replace_pending: 409 with the pending text and the time.
	_, err = dev.api.Enrol(ctx, en2.Code)
	var ae *localapi.APIError
	if !asAPIError(err, &ae) || ae.Status != http.StatusConflict ||
		!strings.Contains(ae.Message, "this device is still connecting to Home (since 20") ||
		!strings.Contains(ae.Message, "bwf enrol --cancel, or Cancel and start again in bwf") {
		t.Fatalf("pending 409: %v", err)
	}
	// With it: the old link ends and the new one starts.
	de, err := dev.api.EnrolWith(ctx, localapi.EnrolRequest{Code: en2.Code, ReplacePending: true})
	if err != nil || de.State != state.LinkConfirmNeeded || de.DeviceName != "laptop-c" {
		t.Fatalf("replace: %+v %v", de, err)
	}
	if !hasEvent(t, dev, "The enrolment with Home was cancelled.") {
		t.Error("no cancel event")
	}
}

func TestEnrolActiveStays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	enrolDevice(t, box, dev, "laptop-a")
	en2, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-c"})
	if err != nil {
		t.Fatal(err)
	}
	for _, replace := range []bool{false, true} {
		_, err = dev.api.EnrolWith(ctx, localapi.EnrolRequest{Code: en2.Code, ReplacePending: replace})
		var ae *localapi.APIError
		if !asAPIError(err, &ae) || ae.Status != http.StatusConflict ||
			!strings.Contains(ae.Message, "this device is already connected to Home; to connect it to another box, run bwf enrol --forget first") {
			t.Fatalf("active 409 (replace_pending %v): %v", replace, err)
		}
	}
	// Cancel of a finished enrolment: the new text.
	err = dev.api.EnrolCancel(ctx)
	if err == nil || !strings.Contains(err.Error(), "the enrolment is finished; to disconnect from Home, use bwf enrol --forget (or Forget this box in bwf's Settings)") {
		t.Errorf("cancel of an active link: %v", err)
	}
	if err := dev.api.EnrolForget(ctx); err != nil {
		t.Errorf("forget of an active link: %v", err)
	}
}

// The waiting_box warning names the way out.
func TestEnrolPendingWarning(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	pendingDevice(t, box, dev, "laptop-a", true)
	self, err := dev.api.DeviceSelf(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, wn := range self.Warnings {
		if wn.Code == "enrol_pending" && strings.Contains(wn.Message, "If that is not possible any more, start again: bwf enrol --cancel, or Cancel and start again in bwf.") {
			return
		}
	}
	t.Errorf("warnings %+v", self.Warnings)
}
