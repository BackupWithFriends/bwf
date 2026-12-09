package localapitest

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

func TestFake(t *testing.T) {
	s := New(t)
	c := s.Client()
	ctx := context.Background()
	s.Set("GET /v1/status", 200, localapi.Status{Role: "device"})
	st, err := c.Status(ctx)
	if err != nil || st.Role != "device" {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	s.SetError("POST /v1/device/run", http.StatusConflict, "conflict", "a backup is already running")
	_, err = c.DeviceRunNow(ctx)
	var ae *localapi.APIError
	if !errors.As(err, &ae) || ae.Status != 409 || ae.Message != "a backup is already running" {
		t.Fatalf("DeviceRunNow = %v", err)
	}
	// An unknown route answers 404 unknown_api.
	_, err = c.WebLogoutAll(ctx)
	if !errors.As(err, &ae) || ae.Code != localapi.CodeUnknownAPI {
		t.Fatalf("unset route: %v", err)
	}
	calls := s.Calls()
	if len(calls) != 3 || calls[1].Method != "POST" || calls[1].Path != "/v1/device/run" || calls[1].Body != "{}" {
		t.Fatalf("calls = %+v", calls)
	}
	// Down closes the kept-alive connection too: the next call finds no
	// daemon. Up brings it back.
	s.Down()
	var nr *localapi.NotRunningError
	if _, err := c.Status(ctx); !errors.As(err, &nr) {
		t.Fatalf("after Down: %v", err)
	}
	s.Up()
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("after Up: %v", err)
	}
	if s.MaxInFlight() != 1 {
		t.Fatalf("MaxInFlight = %d", s.MaxInFlight())
	}
}
