//go:build windows

package tray

import (
	"context"
	"testing"
)

// TestWindowsServiceQuery: the real service manager, with the least
// rights: a running system service reads as running, a missing one is
// an error (and Stop says so instead of waiting).
func TestWindowsServiceQuery(t *testing.T) {
	st, err := NewWindowsService("EventLog").Query()
	if err != nil || !st.Running || st.Stopped {
		t.Errorf("EventLog: %+v %v", st, err)
	}
	if _, err := NewWindowsService("bwfd-no-such-service").Query(); err == nil {
		t.Error("a missing service queried without an error")
	}
	if err := NewServiceUnit(NewWindowsService("bwfd-no-such-service"), "").Stop(context.Background()); err == nil {
		t.Error("stopping a missing service did not fail")
	}
}
