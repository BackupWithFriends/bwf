package state

// stripV8 removes what schema v8 adds (contracts §24.14.3), so that the
// older fixtures' tests can compare the rest with their input.
func stripV8(doc map[string]any) {
	for _, k := range []string{"role", "devices", "pending_enrolments", "device_link", "device"} {
		delete(doc, k)
	}
	settings := doc["settings"].(map[string]any)
	delete(settings, "local_endpoint")
	delete(settings, "device_store_cap_bytes")
	delete(settings["alerts"].(map[string]any), "device_backup_old_days")
	if sets, ok := doc["sets"].([]any); ok {
		for _, b := range sets {
			delete(b.(map[string]any), "source")
			delete(b.(map[string]any), "device_id")
		}
	}
}
