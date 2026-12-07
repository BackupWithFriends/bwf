package state

import (
	"encoding/json"
	"errors"
)

// DefaultAlertSettings are the alert settings of a new box and of a box
// migrated from schema v1: no destination, and the plan §10 thresholds.
func DefaultAlertSettings() AlertSettings {
	return AlertSettings{
		SMTP:             SMTPSettings{Port: DefaultSMTPPort},
		UnreachableAfter: DefaultUnreachableAfter,
		SnapshotMaxAge:   DefaultSnapshotMaxAge,
		QuotaPercent:     DefaultQuotaPercent,
		HoldBurstPercent: DefaultHoldBurstPercent,
		// Schema v7 (contracts §23.3.1, §23.6.2).
		HoldBurstBytes:       DefaultHoldBurstBytes,
		HoldBurstSnapshots:   DefaultHoldBurstSnapshots,
		HoldBurstWeekPercent: DefaultHoldBurstWeekPercent,
		GraceEndingLeadDays:  DefaultGraceEndingLeadDays,
		// Schema v8 (contracts §24.15).
		DeviceBackupOldDays: DefaultDeviceBackupOldDays,
	}
}

// migrateV1toV2 adds what M5 stores (contracts §18.7): settings.alerts with
// the defaults, an empty health record for every pairing, and an empty
// alert outbox. Nothing that exists is changed.
func migrateV1toV2(doc map[string]json.RawMessage) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	alerts, err := json.Marshal(encodeSettings(Settings{Alerts: DefaultAlertSettings()}).Alerts)
	if err != nil {
		return err
	}
	settings["alerts"] = alerts
	if doc["settings"], err = json.Marshal(settings); err != nil {
		return err
	}

	var pairings []map[string]json.RawMessage
	if raw, ok := doc["pairings"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &pairings); err != nil {
			return errors.New("pairings is not a list of objects")
		}
	}
	health, err := json.Marshal(encodeHealth(Health{}))
	if err != nil {
		return err
	}
	for _, p := range pairings {
		if p == nil {
			return errors.New("a pairing is not an object")
		}
		p["health"] = health
	}
	if pairings != nil {
		if doc["pairings"], err = json.Marshal(pairings); err != nil {
			return err
		}
	}
	doc["alert_outbox"] = json.RawMessage(`[]`)
	return nil
}

// migrateV2toV3 adds what M5b stores (contracts §19.3.3): an empty
// recovery record (no household key yet) and no backup sets. Quota alerts
// become pairing-wide in M5b (contracts §19.7), so an active quota alert
// stored for repository "default" is rewritten to repository "". Nothing
// else changes; the outbox is left as it is (a pending "cleared" for such
// an alert will carry "" where its "started" carried "default"; receivers
// de-duplicate by id).
func migrateV2toV3(doc map[string]json.RawMessage) error {
	var pairings []map[string]json.RawMessage
	if raw, ok := doc["pairings"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &pairings); err != nil {
			return errors.New("pairings is not a list of objects")
		}
	}
	for _, p := range pairings {
		if p == nil {
			return errors.New("a pairing is not an object")
		}
		var h map[string]json.RawMessage
		if err := json.Unmarshal(p["health"], &h); err != nil || h == nil {
			return errors.New("a pairing's health is not an object")
		}
		var active []map[string]json.RawMessage
		if raw, ok := h["active_alerts"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &active); err != nil {
				return errors.New("health.active_alerts is not a list of objects")
			}
		}
		changed := false
		for _, a := range active {
			if a == nil {
				return errors.New("an active alert is not an object")
			}
			var cond, repo string
			_ = json.Unmarshal(a["condition"], &cond)
			_ = json.Unmarshal(a["repository"], &repo)
			if (cond == "quota_my_data" || cond == "quota_their_data") && repo == "default" {
				a["repository"] = json.RawMessage(`""`)
				changed = true
			}
		}
		if !changed {
			continue
		}
		var err error
		if h["active_alerts"], err = json.Marshal(active); err != nil {
			return err
		}
		if p["health"], err = json.Marshal(h); err != nil {
			return err
		}
	}
	if pairings != nil {
		raw, err := json.Marshal(pairings)
		if err != nil {
			return err
		}
		doc["pairings"] = raw
	}
	doc["recovery"] = json.RawMessage(`{"household_key":""}`)
	doc["sets"] = json.RawMessage(`[]`)
	return nil
}
