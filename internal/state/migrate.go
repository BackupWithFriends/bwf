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
