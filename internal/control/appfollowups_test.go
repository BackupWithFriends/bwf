package control

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestFollowupFieldsRoundTrip: the fields the owner follow-ups add to the
// hold report and the device status (contracts §25.7) survive the wire,
// and a message from an older storer or box, which has none of them,
// reads as "not known": no first data, changes not at once, no limit and
// nothing full.
func TestFollowupFieldsRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)
	rep := HoldReport{FirstDataAt: &at, ChangesAtOnce: false}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"first_data_at":"2026-12-07T09:30:00Z"`) || strings.Contains(string(raw), "changes_at_once") {
		t.Errorf("hold report on the wire: %s", raw)
	}
	var back HoldReport
	if err := json.Unmarshal(raw, &back); err != nil || back.FirstDataAt == nil || !back.FirstDataAt.Equal(at) || back.ChangesAtOnce {
		t.Errorf("hold report back: %+v %v", back, err)
	}
	raw, _ = json.Marshal(HoldReport{ChangesAtOnce: true})
	if !strings.Contains(string(raw), `"changes_at_once":true`) || strings.Contains(string(raw), "first_data_at") {
		t.Errorf("an empty area's report: %s", raw)
	}
	var old HoldReport
	if err := json.Unmarshal([]byte(`{"effective":{"days":30}}`), &old); err != nil || old.FirstDataAt != nil || old.ChangesAtOnce {
		t.Errorf("an older storer's report: %+v %v", old, err)
	}

	st := DeviceStatus{QuotaBytes: 50e9, UsedBytes: 49_900_000_000, StoreFull: StoreFullQuota}
	raw, _ = json.Marshal(st)
	for _, want := range []string{`"quota_bytes":50000000000`, `"used_bytes":49900000000`, `"store_full":"quota"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("client status on the wire lacks %s: %s", want, raw)
		}
	}
	var ds DeviceStatus
	if err := json.Unmarshal(raw, &ds); err != nil || ds.QuotaBytes != st.QuotaBytes || ds.UsedBytes != st.UsedBytes || ds.StoreFull != StoreFullQuota {
		t.Errorf("client status back: %+v %v", ds, err)
	}
	var oldBox DeviceStatus
	if err := json.Unmarshal([]byte(`{"set_id":"x","copies":[],"warnings":[]}`), &oldBox); err != nil ||
		oldBox.QuotaBytes != 0 || oldBox.UsedBytes != 0 || oldBox.StoreFull != "" {
		t.Errorf("an older server's status: %+v %v", oldBox, err)
	}
}
