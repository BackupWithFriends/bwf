package state

import (
	"encoding/json"
	"errors"
)

// Schema v10 (contracts §29, device codes like invites).
//
// Devices get join_notice_dismissed_at: the box shows "X joined" for
// JoinNoticeDays after a device joins, until the owner dismisses it.
// Devices of earlier schemas were confirmed by the owner, so their notice
// is dismissed at their enrolment. Pending enrolments of earlier builds
// had codes of the old format, which no device can enter any more, and a
// device's unfinished link waited for a confirmation that no longer
// exists: both are dropped (the owner makes a new code).

// JoinNoticeDays is how long a box shows that a device joined.
const JoinNoticeDays = 7

// ConfirmDays is how long a device that continues an earlier set waits
// for the owner's confirmation before the box revokes it (§29.12).
const ConfirmDays = 7

func migrateV9toV10(doc map[string]json.RawMessage) error {
	var devices []map[string]json.RawMessage
	if raw, ok := doc["devices"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &devices); err != nil {
			return errors.New("devices is not a list of objects")
		}
	}
	for _, d := range devices {
		if d == nil {
			return errors.New("a device is not an object")
		}
		at, ok := d["enrolled_at"]
		if !ok {
			return errors.New("a device has no enrolled_at")
		}
		d["join_notice_dismissed_at"] = at
	}
	var err error
	if devices != nil {
		if doc["devices"], err = json.Marshal(devices); err != nil {
			return err
		}
	}
	if raw, ok := doc["pending_enrolments"]; ok && string(raw) != "null" {
		doc["pending_enrolments"] = json.RawMessage(`[]`)
	}
	if raw, ok := doc["device_link"]; ok && string(raw) != "null" {
		var link struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(raw, &link); err != nil {
			return errors.New("device_link is not an object")
		}
		if link.State == LinkConfirmNeeded || link.State == LinkWaitingBox {
			doc["device_link"] = json.RawMessage(`null`)
		}
	}
	return nil
}
