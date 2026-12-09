package state

// stripV8 removes what schema v8 adds (contracts §24.14.3), so that the
// older fixtures' tests can compare the rest with their input.
func stripV8(doc map[string]any) {
	stripV9(doc)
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

// stripV9 removes what schema v9 adds (contracts §25.8). A migrated file
// has no first_data_at (the migration does not set it) and no pending
// enrolment's quota_bytes beyond the list's own (v8 had none).
func stripV9(doc map[string]any) {
	delete(doc["settings"].(map[string]any), "device_default_quota_bytes")
	if ps, ok := doc["pending_enrolments"].([]any); ok {
		for _, p := range ps {
			delete(p.(map[string]any), "quota_bytes")
		}
	}
	if ps, ok := doc["pairings"].([]any); ok {
		for _, p := range ps {
			if h, ok := p.(map[string]any)["hold"].(map[string]any); ok {
				delete(h, "first_data_at")
			}
		}
	}
}

// stripV10 removes what schema v10 added (contracts §29).
func stripV10(doc map[string]any) {
	if ds, ok := doc["devices"].([]any); ok {
		for _, d := range ds {
			delete(d.(map[string]any), "join_notice_dismissed_at")
		}
	}
}
