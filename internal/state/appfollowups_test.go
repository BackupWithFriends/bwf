package state

import (
	"os"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"strings"
	"testing"
	"time"
)

// Owner follow-ups after laptop app slice 1 (contracts §25).

// TestSetAtOnceAndApply: before the first data every change applies at
// once, in both directions, and drops a pending one; after it, Apply is
// Change (C1..C3) (contracts §25.6.2).
func TestSetAtOnceAndApply(t *testing.T) {
	day := 24 * time.Hour
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	d := func(n int) HoldValue { return HoldValue{Days: n} }

	var h Hold
	r := NewHoldRecord(t0)
	if !h.Apply(&r, d(7), t0, day, true) || r.Value != d(7) || r.Pending != nil || !r.Since.Equal(t0) {
		t.Fatalf("a shortening before data: %+v", r)
	}
	if !h.Apply(&r, d(90), t0.Add(time.Hour), day, true) || r.Value != d(90) || r.Pending != nil {
		t.Fatalf("a lengthening before data: %+v", r)
	}
	if !h.Apply(&r, HoldValue{UntilApproved: true}, t0.Add(2*time.Hour), day, true) || !r.Value.UntilApproved {
		t.Fatalf("until approved before data: %+v", r)
	}
	if !h.Apply(&r, d(7), t0.Add(3*time.Hour), day, true) || r.Value != d(7) || r.Pending != nil {
		t.Fatalf("leaving until approved before data: %+v", r)
	}
	// The same value again changes nothing.
	if h.Apply(&r, d(7), t0.Add(4*time.Hour), day, true) {
		t.Fatalf("a re-send before data changed the record: %+v", r)
	}
	// A pending change (from an earlier rule) is dropped by SetAtOnce.
	r.Pending = &HoldPending{Value: d(14), RecordedAt: t0, EffectiveAt: t0.Add(7 * day)}
	if !h.Apply(&r, d(7), t0.Add(5*time.Hour), day, true) || r.Pending != nil || r.Value != d(7) {
		t.Fatalf("the same value with a pending change: %+v", r)
	}

	// An area not known empty (not served yet): C1..C3, failing closed.
	u := NewHoldRecord(t0)
	if !h.Apply(&u, d(7), t0, day, false) || u.Value != DefaultHold() || u.Pending == nil {
		t.Fatalf("a shortening with the area unknown: %+v", u)
	}
	if h.ChangesAtOnce(false) || !h.ChangesAtOnce(true) {
		t.Fatal("ChangesAtOnce before the first data")
	}

	// After the first data: C3, the shortening waits the old period.
	h.FirstDataAt = t0.Add(6 * time.Hour)
	if !h.HoldsData() || h.ChangesAtOnce(true) {
		t.Fatal("HoldsData")
	}
	h.Apply(&r, d(30), t0.Add(7*time.Hour), day, true) // C2: at once
	if r.Value != d(30) || r.Pending != nil {
		t.Fatalf("a lengthening after data: %+v", r)
	}
	at := t0.Add(8 * time.Hour)
	if !h.Apply(&r, d(7), at, day, true) || r.Value != d(30) || r.Pending == nil || !r.Pending.EffectiveAt.Equal(at.Add(30*day)) {
		t.Fatalf("a shortening after data: %+v", r)
	}
}

// TestFirstDataAtRoundTrip: hold.first_data_at is stored and read back
// (omitted while unset).
func TestFirstDataAtRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := st.Update(func(s *State) error {
		populate(t, s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if raw := readFile(t, st.Path()); strings.Contains(raw, "first_data_at") {
		t.Fatal("first_data_at stored while unset")
	}
	if err := st.Update(func(s *State) error {
		s.Pairings[0].Hold.FirstDataAt = at
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := mustOpen(t, dir).Get()
	if !got.Pairings[0].Hold.FirstDataAt.Equal(at) {
		t.Fatalf("first_data_at = %v", got.Pairings[0].Hold.FirstDataAt)
	}
	if raw := readFile(t, st.Path()); !strings.Contains(raw, `"first_data_at": "2026-12-07T10:00:00Z"`) {
		t.Fatal("first_data_at not stored as RFC 3339")
	}
}

// TestDeviceScheduleWindow: a device's window may be up to 12 hours and
// less than the interval; a box set keeps the 1-hour jitter (§25.5).
func TestDeviceScheduleWindow(t *testing.T) {
	sc := Schedule{Interval: 24 * time.Hour, At: "18:00", Jitter: 12 * time.Hour}
	if err := sc.ValidateDevice(); err != nil {
		t.Fatalf("12 h window: %v", err)
	}
	if err := sc.Validate(); err == nil {
		t.Fatal("a box set accepts a 12 h jitter")
	}
	for name, bad := range map[string]Schedule{
		"13 h":           {Interval: 24 * time.Hour, At: "18:00", Jitter: 13 * time.Hour},
		"negative":       {Interval: 24 * time.Hour, At: "18:00", Jitter: -time.Second},
		"fraction":       {Interval: 24 * time.Hour, At: "18:00", Jitter: time.Second + 1},
		"not < interval": {Interval: 6 * time.Hour, At: "18:00", Jitter: 6 * time.Hour},
		"bad at":         {Interval: 24 * time.Hour, At: "25:00", Jitter: time.Hour},
		"bad interval":   {Interval: 5 * time.Hour, At: "18:00", Jitter: time.Hour},
	} {
		if bad.ValidateDevice() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := deviceState(t)
	s.Device.Schedule.Jitter = 8 * time.Hour
	if err := s.Validate(); err != nil {
		t.Fatalf("a device state with an 8 h window: %v", err)
	}
}

// TestDeviceWebListen: a device's stored listen address is loopback or
// off (§25.1.1); a box's is unchanged.
func TestDeviceWebListen(t *testing.T) {
	for _, ok := range []string{"", "off", "127.0.0.1:8420", "[::1]:8420", "127.0.0.2:9000"} {
		if err := CheckDeviceWebListen(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{":8420", "0.0.0.0:8420", "[::]:8420", "192.168.1.5:8420", "localhost:8420", "[fe80::1%eth0]:8420", "127.0.0.1"} {
		if CheckDeviceWebListen(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if !IsLoopbackListen("[::ffff:127.0.0.1]:8420") {
		t.Error("an IPv4-mapped loopback address is loopback")
	}
	s := deviceState(t)
	s.Settings.Web.Listen = ":8420"
	if err := s.Validate(); err == nil {
		t.Fatal("a device state listening on every address is valid")
	}
	b := boxWithDevice(t)
	b.Settings.Web.Listen = ":8420"
	if err := b.Validate(); err != nil {
		t.Fatalf("a box listening on every address: %v", err)
	}
}

// TestDeviceSetCeiling: device sets are bounded by MaxDeviceSets, apart
// from the box's own MaxSets; there is no device cap below it (§25.4).
func TestDeviceSetCeiling(t *testing.T) {
	s := boxWithDevice(t)
	ts := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	add := func(n int) {
		for i := 0; i < n; i++ {
			id := hexID(len(s.Sets) + 1000)
			devID := hexID(len(s.Devices) + 5000)
			s.Sets = append(s.Sets, BackupSet{ID: id, Label: "Laptop " + id[24:], Source: SetSourceDevice, DeviceID: devID,
				Schedule: Schedule{Interval: 24 * time.Hour, At: "03:00"}, Retention: DefaultRetention(), CreatedAt: ts})
			dv := s.Devices[0]
			dv.ID, dv.Name, dv.SetID, dv.PublicKey = devID, "Laptop "+id[24:], id, newKey(t)
			dv.Runs = nil
			s.Devices = append(s.Devices, dv)
		}
	}
	add(MaxSets + 10) // more device sets than the box's own limit
	if err := s.Validate(); err != nil {
		t.Fatalf("%d device sets: %v", len(s.Devices), err)
	}
	box, dev := s.CountSets()
	if dev != len(s.Devices) || box != len(s.Sets)-dev {
		t.Fatalf("CountSets = %d, %d", box, dev)
	}
	add(MaxDeviceSets - dev)
	if err := s.Validate(); err != nil {
		t.Fatalf("%d device sets: %v", MaxDeviceSets, err)
	}
	add(1)
	if err := s.Validate(); err == nil {
		t.Fatalf("%d device sets are valid", MaxDeviceSets+1)
	}
}

// hexID is a 32-character hex id made from n.
func hexID(n int) string {
	const hexdigits = "0123456789abcdef"
	b := []byte(strings.Repeat("0", 32))
	for i := 31; n > 0; i-- {
		b[i] = hexdigits[n%16]
		n /= 16
	}
	return string(b)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestQuotaBounds: the default limit for new devices and a pending
// enrolment's limit are at most MaxQuotaBytes, which equals the local
// API's MaxQuota (contracts §25.8).
func TestQuotaBounds(t *testing.T) {
	if MaxQuotaBytes != localapi.MaxQuota {
		t.Fatalf("MaxQuotaBytes %d, localapi.MaxQuota %d", uint64(MaxQuotaBytes), uint64(localapi.MaxQuota))
	}
	s := boxWithDevice(t)
	s.Settings.DeviceDefaultQuotaBytes = MaxQuotaBytes
	if err := s.Validate(); err != nil {
		t.Fatalf("the largest default limit: %v", err)
	}
	s.Settings.DeviceDefaultQuotaBytes = MaxQuotaBytes + 1
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "device_default_quota_bytes") {
		t.Fatalf("a default limit above the largest: %v", err)
	}
	s.Settings.DeviceDefaultQuotaBytes = 0
	s.PendingEnrolments = append(s.PendingEnrolments, PendingEnrolment{QuotaBytes: MaxQuotaBytes + 1})
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "quota_bytes") {
		t.Fatalf("an enrolment's limit above the largest: %v", err)
	}
}
