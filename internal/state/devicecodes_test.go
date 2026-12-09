package state

import (
	"encoding/json"
	"testing"
	"time"
)

// TestMigrateV9toV10: devices get their join notice dismissed at their
// enrolment; pending enrolments and an unfinished device link are
// dropped; an active link stays (contracts §29).
func TestMigrateV9toV10(t *testing.T) {
	doc := map[string]json.RawMessage{
		"devices":            json.RawMessage(`[{"id":"a","enrolled_at":"2026-01-02T03:04:05Z"}]`),
		"pending_enrolments": json.RawMessage(`[{"id":"p"}]`),
		"device_link":        json.RawMessage(`null`),
	}
	if err := migrateV9toV10(doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["devices"]) != `[{"enrolled_at":"2026-01-02T03:04:05Z","id":"a","join_notice_dismissed_at":"2026-01-02T03:04:05Z"}]` {
		t.Errorf("devices %s", doc["devices"])
	}
	if string(doc["pending_enrolments"]) != `[]` || string(doc["device_link"]) != `null` {
		t.Errorf("pending %s link %s", doc["pending_enrolments"], doc["device_link"])
	}
	for st, kept := range map[string]bool{LinkConfirmNeeded: false, LinkWaitingBox: false, LinkActive: true, LinkRevoked: true} {
		doc := map[string]json.RawMessage{"device_link": json.RawMessage(`{"state":"` + st + `"}`)}
		if err := migrateV9toV10(doc); err != nil {
			t.Fatal(err)
		}
		if got := string(doc["device_link"]) != "null"; got != kept {
			t.Errorf("%s: kept %v", st, got)
		}
	}
	if err := migrateV9toV10(map[string]json.RawMessage{"devices": json.RawMessage(`[{"id":"a"}]`)}); err == nil {
		t.Error("a device without enrolled_at")
	}
}

func TestJoinNotice(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	d := Device{EnrolledAt: at}
	if !d.JoinNotice(at.Add(time.Hour)) || !d.JoinNotice(at.AddDate(0, 0, 7).Add(-time.Second)) || d.JoinNotice(at.AddDate(0, 0, 7)) {
		t.Error("7 days")
	}
	d.JoinNoticeDismissedAt = at.Add(time.Minute)
	if d.JoinNotice(at.Add(time.Hour)) {
		t.Error("dismissed")
	}
}

func TestConfirmNeededRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	d := Device{EnrolledAt: at, ConfirmNeeded: true, JoinNoticeDismissedAt: at}
	if !d.JoinNotice(at.AddDate(0, 0, 30)) || !d.ConfirmBy().Equal(at.AddDate(0, 0, 7)) {
		t.Error("confirm notice")
	}
}
