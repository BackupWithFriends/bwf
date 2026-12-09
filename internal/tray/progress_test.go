package tray

import (
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// TestDeriveProgress: a running backup's progress (row 5) and a wait for
// the box (row 10) on a device, and a box set's backup (box row 2)
// (contracts §28.5.5).
func TestDeriveProgress(t *testing.T) {
	full := &localapi.RunProgress{FilesDone: 1234, FilesTotal: 5678, BytesDone: 2_100_000_000, BytesTotal: 8_400_000_000, SecondsLeft: 720}
	for _, c := range []struct {
		name, head, detail string
		mut                func(*localapi.DeviceSelf)
	}{
		{"5 before progress", "Backing up now", "", func(d *localapi.DeviceSelf) { d.Run.State = "running" }},
		{"5 progress", "Backing up: 2.1 GB of 8.4 GB", "1,234 of 5,678 files, about 12 minutes left",
			func(d *localapi.DeviceSelf) { d.Run.State = "running"; d.Run.Progress = full }},
		{"5 scanning", "Backing up: 2.1 GB so far", "1,234 files", func(d *localapi.DeviceSelf) {
			d.Run.State = "running"
			d.Run.Progress = &localapi.RunProgress{FilesDone: 1234, BytesDone: 2_100_000_000}
		}},
		{"10 seen", "Waiting for Home Box", "Home Box not reachable since yesterday at 20:00", func(d *localapi.DeviceSelf) {
			d.Run.State = "waiting"
			d.Run.WaitingSince = now.Add(-time.Hour)
			d.Box.Connection = "connecting"
			d.Box.LastSeenAt = time.Date(2025, 12, 2, 20, 0, 0, 0, zone)
		}},
		{"10 never seen", "Waiting for Home Box", "Home Box has not been reachable yet", func(d *localapi.DeviceSelf) {
			d.Run.State = "waiting"
			d.Box.Connection = "connecting"
		}},
		// Waiting under another headline still says why (a departure
		// from row 10 alone, contracts §28.5 as built).
		{"10 under paused", "Backups paused", "Home Box has not been reachable yet", func(d *localapi.DeviceSelf) {
			d.Run.State = "waiting"
			d.Paused = true
		}},
		{"idle", "Backups are up to date", "", nil},
	} {
		m := derive(devStatus(), c.mut)
		sh := shown(m)
		if sh[ItemHeadline] != c.head || sh[ItemDetail] != c.detail {
			t.Errorf("%s: headline %q, detail %q; want %q, %q", c.name, sh[ItemHeadline], sh[ItemDetail], c.head, c.detail)
		}
	}
	// A device not enrolled shows no detail even with a stale state.
	m := derive(devStatus(), func(d *localapi.DeviceSelf) { d.Link.State = "none"; d.Run.State = "waiting" })
	if _, ok := shown(m)[ItemDetail]; ok {
		t.Errorf("not connected shows a detail: %v", shown(m))
	}

	// Box row 2: the first running set by label.
	st := boxStatus()
	st.Sets[0].Run.State, st.Sets[0].Run.Operation, st.Sets[0].Run.Progress = "running", "backup", full
	m = deriveBoxWith(st, &localapi.AlertList{})
	if m.Icon != icons.Busy || m.Items[ItemHeadline].Title != "Backing up "+st.Sets[0].Label+": 2.1 GB of 8.4 GB" {
		t.Errorf("server with progress: %v %q", m.Icon, m.Items[ItemHeadline].Title)
	}
	st.Sets[0].Run.Progress = &localapi.RunProgress{BytesDone: 5_000_000}
	if h := deriveBoxWith(st, nil).Items[ItemHeadline].Title; h != "Backing up "+st.Sets[0].Label+": 5 MB so far" {
		t.Errorf("server scanning: %q", h)
	}
	st.Sets[0].Run.Progress = nil
	if h := deriveBoxWith(st, nil).Items[ItemHeadline].Title; h != "Backing up now ("+st.Sets[0].Label+")" {
		t.Errorf("server before progress: %q", h)
	}
}
