package state

// Schema v9 (contracts §25.8): the owner follow-ups after laptop app
// slice 1. A pairing's hold records when this box's area for the partner
// first held backup data (Hold.FirstDataAt; hold changes apply at once
// until then, §25.6); the box has a default storage limit for new devices
// and a pending enrolment carries its new device's limit (§25.2); a
// device's web UI listens on loopback only (§25.1); device sets are
// bounded by MaxDeviceSets instead of the 32-device cap (§25.4); and a
// device's backup window may be up to MaxDeviceWindow (§25.5). These are
// in hold.go, devices.go, sets.go and web.go; this file holds the
// migration.

import (
	"encoding/json"
	"errors"
)

// migrateV8toV9 adds what the follow-ups store (contracts §25.8):
// settings.device_default_quota_bytes 0 (no limit), quota_bytes 0 on
// every pending enrolment, and, in a device's state, a web listen address
// that is not loopback (a v8 device could store ":8420") replaced by the
// device default, because v9 refuses it (§25.1.1). Holds are not touched:
// the migration cannot see the disk, so first_data_at is set by the
// daemon's first scan of each area (§25.6.4).
func migrateV8toV9(doc map[string]json.RawMessage) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	settings["device_default_quota_bytes"] = json.RawMessage(`0`)

	var role string
	if raw, ok := doc["role"]; ok {
		if err := json.Unmarshal(raw, &role); err != nil {
			return errors.New("role is not a string")
		}
	}
	if role == RoleDevice {
		var web map[string]json.RawMessage
		if err := json.Unmarshal(settings["web"], &web); err != nil || web == nil {
			return errors.New("settings.web is not an object")
		}
		var listen string
		if raw, ok := web["listen"]; ok {
			if err := json.Unmarshal(raw, &listen); err != nil {
				return errors.New("settings.web.listen is not a string")
			}
		}
		if CheckDeviceWebListen(listen) != nil {
			web["listen"] = json.RawMessage(`"` + DefaultDeviceWebListen + `"`)
			b, err := json.Marshal(web)
			if err != nil {
				return err
			}
			settings["web"] = b
		}
	}
	var err error
	if doc["settings"], err = json.Marshal(settings); err != nil {
		return err
	}

	var pending []map[string]json.RawMessage
	if raw, ok := doc["pending_enrolments"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &pending); err != nil {
			return errors.New("pending_enrolments is not a list of objects")
		}
	}
	for _, p := range pending {
		if p == nil {
			return errors.New("a pending enrolment is not an object")
		}
		p["quota_bytes"] = json.RawMessage(`0`)
	}
	if pending != nil {
		if doc["pending_enrolments"], err = json.Marshal(pending); err != nil {
			return err
		}
	}
	return nil
}
