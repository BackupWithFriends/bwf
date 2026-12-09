package daemon

// Ending an enrolment in progress with one action (contracts §28.1.3).

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// pendingDevice makes a code on box, stops box, and enrols dev with it:
// the device's answer is posted and its link waits for the box
// (waiting_box) until the box runs again (box.start()) and reads it.
func pendingDevice(t *testing.T, box, dev *testBox, name string) (localapi.DeviceEnrolment, localapi.Enrolment) {
	t.Helper()
	ctx := context.Background()
	en, err := box.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	box.stop()
	de, err := dev.api.Enrol(ctx, en.Code)
	if err != nil || de.State != state.LinkWaitingBox {
		t.Fatalf("connect: %+v %v", de, err)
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
	for _, c := range []struct {
		name string
		want string
	}{{"laptop-b", state.LinkWaitingBox}} {
		box := w.newBox("Home", deviceBoxConfig)
		dev := w.newBox(c.name, deviceConfig)
		de, _ := pendingDevice(t, box, dev, c.name)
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
		if !hasEvent(t, dev, "The connection with Home was cancelled.") {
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
	if code != http.StatusConflict || !strings.Contains(body, "this computer is not connected to a server; there is nothing to forget") {
		t.Errorf("forget without a link: %d %s", code, body)
	}
}

func TestEnrolReplacePending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	box2 := w.newBox("Home 2", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	_, _ = pendingDevice(t, box, dev, "laptop-a")
	en2, err := box2.api.AddDevice(ctx, localapi.DeviceAddRequest{Name: "laptop-c"})
	if err != nil {
		t.Fatal(err)
	}
	// Without replace_pending: 409 with the pending text and the time.
	_, err = dev.api.Enrol(ctx, en2.Code)
	var ae *localapi.APIError
	if !asAPIError(err, &ae) || ae.Status != http.StatusConflict ||
		!strings.Contains(ae.Message, "this computer is still connecting to Home (since 20") ||
		!strings.Contains(ae.Message, "bwf connect --cancel, or Cancel and start again in bwf") {
		t.Fatalf("pending 409: %v", err)
	}
	// With it: the old link ends and the new one starts.
	de, err := dev.api.EnrolWith(ctx, localapi.EnrolRequest{Code: en2.Code, ReplacePending: true})
	if err != nil || de.State != state.LinkWaitingBox || de.DeviceName != "laptop-c" {
		t.Fatalf("replace: %+v %v", de, err)
	}
	if !hasEvent(t, dev, "The connection with Home was cancelled.") {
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
			!strings.Contains(ae.Message, "this computer is already connected to Home; to connect it to another server, run bwf connect --forget first") {
			t.Fatalf("active 409 (replace_pending %v): %v", replace, err)
		}
	}
	// Cancel of a finished enrolment: the new text.
	err = dev.api.EnrolCancel(ctx)
	if err == nil || !strings.Contains(err.Error(), "the connection is finished; to disconnect from Home, use bwf connect --forget (or Forget this server in bwf's Settings)") {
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
	pendingDevice(t, box, dev, "laptop-a")
	self, err := dev.api.DeviceSelf(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, wn := range self.Warnings {
		if wn.Code == "enrol_pending" && strings.Contains(wn.Message, "Connecting to Home. If it does not connect, ask the server for a new code and start again: bwf connect --cancel, or Cancel and start again in bwf.") {
			return
		}
	}
	t.Errorf("warnings %+v", self.Warnings)
}
