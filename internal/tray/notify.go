package tray

import (
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Notifications (contracts §28.6): the few changes on a device that the
// tray tells the user about, outside its menu.

// Notifier shows one desktop notification. It must return within 5 s.
type Notifier interface {
	Notify(title, body string) error
}

// NotifyKind names what a notification is about.
type NotifyKind string

// The kinds of notification (contracts §28.6.1).
const (
	NotifyFirstBackup NotifyKind = "first_backup"
	NotifyFailed      NotifyKind = "backup_failed"
	NotifyOld         NotifyKind = "backup_old"
	NotifyRevoked     NotifyKind = "revoked"
)

// Notification is one desktop notification to show.
type Notification struct {
	Kind        NotifyKind
	Title, Body string
}

// NotifySettings are the user's choices (the settings file, §28.6.4).
type NotifySettings struct {
	On        bool // default true
	AfterDays int  // 1..365, default 3
}

// Defaults and limits of NotifySettings.
const (
	DefaultNotifyAfterDays = 3
	MinNotifyAfterDays     = 1
	MaxNotifyAfterDays     = 365
)

// DefaultNotifySettings are the settings without a file.
func DefaultNotifySettings() NotifySettings {
	return NotifySettings{On: true, AfterDays: DefaultNotifyAfterDays}
}

// NotifyMemory is what the tray has already told, kept across restarts
// (§28.6.4). Its times are stored in UTC without a monotonic reading, so
// that a value read back from the file equals the one written.
type NotifyMemory struct {
	FirstBackupDone    bool      `json:"first_backup_done"`
	InFailure          bool      `json:"in_failure"`
	ActiveSince        time.Time `json:"active_since,omitzero"`
	OldNotifiedFor     time.Time `json:"old_notified_for,omitzero"`
	RevokedNotifiedKey string    `json:"revoked_notified_key,omitempty"`
}

// Equal reports whether m and o hold the same memory (times compared as
// instants).
func (m NotifyMemory) Equal(o NotifyMemory) bool {
	return m.FirstBackupDone == o.FirstBackupDone && m.InFailure == o.InFailure &&
		m.ActiveSince.Equal(o.ActiveSince) && m.OldNotifiedFor.Equal(o.OldNotifiedFor) &&
		m.RevokedNotifiedKey == o.RevokedNotifiedKey
}

// Lengths of a notification, in runes.
const (
	maxNotifyTitle = 60
	maxNotifyBody  = 200
	maxNotifyMsg   = 120
)

// storedTime is t as the memory keeps it.
func storedTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Round(0)
}

// Decide returns the notifications to show for this status and the new
// memory (contracts §28.6.1). It is pure. baseline is true for the first
// device status seen while the settings file has no "memory" object (no
// file, or a file that only the flags wrote): the memory is then set from
// the status and nothing is returned. With notifications off the memory
// is updated in the same way and nothing is returned, so that turning
// them on later does not replay old news.
func Decide(st *localapi.Status, now time.Time, loc *time.Location,
	set NotifySettings, mem NotifyMemory, baseline bool) ([]Notification, NotifyMemory) {
	if st == nil || st.Role != roleDevice || st.Device == nil {
		return nil, mem
	}
	if loc == nil {
		loc = time.Local
	}
	if set.AfterDays < MinNotifyAfterDays || set.AfterDays > MaxNotifyAfterDays {
		set.AfterDays = DefaultNotifyAfterDays
	}
	dv := st.Device
	L, R := dv.Link.State, dv.Run
	if L == "" {
		L = "none"
	}
	S := len(dv.Sources) > 0
	box := clean(dv.Link.BoxName, maxName)
	if box == "" {
		box = clean(dv.Box.Name, maxName)
	}
	if box == "" {
		box = "your server"
	}
	var out []Notification
	add := func(kind NotifyKind, title, body string) {
		out = append(out, Notification{Kind: kind, Title: cut(title, maxNotifyTitle), Body: cut(body, maxNotifyBody)})
	}

	// 1. The first backup.
	if !mem.FirstBackupDone && !R.LastSuccessAt.IsZero() {
		mem.FirstBackupDone = true
		add(NotifyFirstBackup, "First backup done", "Your files are now backed up to "+box+".")
	}

	// 2. A failure streak: told once, at its start.
	unavailable := R.State == localapi.RunUnavailable
	if unavailable || R.LastError != "" {
		if !mem.InFailure {
			mem.InFailure = true
			msg := clean(R.LastError, maxNotifyMsg)
			var body string
			switch {
			case unavailable && msg != "":
				body = "bwf cannot back up: " + msg + ". Open bwf to see why."
			case unavailable:
				body = "bwf cannot back up. Open bwf to see why."
			case msg != "":
				body = "The backup to " + box + " failed: " + msg + ". Open bwf to see why."
			default:
				body = "The backup to " + box + " failed. Open bwf to see why."
			}
			add(NotifyFailed, "Backup failed", body)
		}
	} else {
		mem.InFailure = false
	}

	// 3. Nothing backed up for a while: once per base.
	if L == "active" && S && !dv.Paused {
		if mem.ActiveSince.IsZero() {
			mem.ActiveSince = storedTime(now)
		}
		base := storedTime(R.LastSuccessAt)
		if base.IsZero() {
			base = mem.ActiveSince
		}
		after := time.Duration(set.AfterDays) * 24 * time.Hour
		if now.Sub(base) >= after && !mem.OldNotifiedFor.Equal(base) {
			mem.OldNotifiedFor = base
			days := int(now.Sub(base) / (24 * time.Hour))
			// "since Tuesday at 15:04": when's "on" does not follow "since".
			body := "Nothing was backed up to " + box + " since " + strings.TrimPrefix(when(base, now, loc), "on ") + ". Open bwf to check."
			if R.LastSuccessAt.IsZero() {
				body = "Nothing has been backed up to " + box + " yet. Open bwf to check."
			}
			add(NotifyOld, "No backup for "+plural(days, "day"), body)
		}
	} else {
		mem.ActiveSince = time.Time{}
	}

	// 4. Removed from the box: once per box.
	if L == "revoked" {
		if key := revokedKey(dv); mem.RevokedNotifiedKey != key {
			mem.RevokedNotifiedKey = key
			add(NotifyRevoked, "Removed from "+box, "This computer no longer backs up to "+box+". Open bwf to see what to do.")
		}
	} else {
		mem.RevokedNotifiedKey = ""
	}

	if baseline || !set.On {
		return nil, mem
	}
	return out, mem
}

// revokedKey names the box a revocation came from: its public key (from
// the box, else from the link), or "unknown" when the daemon gives
// neither, so that an empty key still counts as told.
func revokedKey(dv *localapi.DeviceSelf) string {
	switch {
	case dv.Box.PublicKey != "":
		return dv.Box.PublicKey
	case dv.Link.BoxPublicKey != "":
		return dv.Link.BoxPublicKey
	}
	return "unknown"
}
