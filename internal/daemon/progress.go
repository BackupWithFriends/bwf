package daemon

import (
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic"
)

// progressEvery is the least time between two stored progress updates of
// a backup (contracts §28.5.4): restic sends about one status line a
// second, and the lines in between are dropped.
const progressEvery = 2 * time.Second

// progressRecorder returns a restic Progress callback that passes the
// first status line to store at once, then one line at most every
// progressEvery by now's clock. restic calls it from one goroutine, so it
// needs no lock of its own. Progress is never logged and makes no event.
func progressRecorder(now func() time.Time, store func(localapi.RunProgress)) func(restic.BackupProgress) {
	var last time.Time
	stored := false
	return func(p restic.BackupProgress) {
		t := now()
		if stored && t.Sub(last) < progressEvery {
			return
		}
		stored, last = true, t
		store(localapi.RunProgress{
			FilesDone: p.FilesDone, FilesTotal: p.FilesTotal,
			BytesDone: p.BytesDone, BytesTotal: p.BytesTotal,
			SecondsLeft: max(p.SecondsRemaining, 0), UpdatedAt: t.UTC(),
		})
	}
}

// setDevRunStateLocked sets the device's run state and keeps
// run.WaitingSince: set when the state becomes waiting, cleared when it
// leaves it (memory only). The caller holds d.dev.mu.
func (d *Daemon) setDevRunStateLocked(st string) {
	if st == localapi.DeviceRunWaiting {
		if d.dev.run.State != localapi.DeviceRunWaiting || d.dev.run.WaitingSince.IsZero() {
			d.dev.run.WaitingSince = d.now().UTC()
		}
	} else {
		d.dev.run.WaitingSince = time.Time{}
	}
	if st != localapi.DeviceRunRunning {
		d.dev.run.Progress = nil
	}
	d.dev.run.State = st
}
