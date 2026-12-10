package tray

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// ItemID names a menu item; the order is the menu's (contracts §26.5.1).
// The backend puts a separator before the items SeparatorBefore names.
type ItemID int

const (
	ItemHeadline  ItemID = iota // disabled label
	ItemDetail                  // disabled label: why bwfd does not answer (contracts §28.1.4)
	ItemLast                    // disabled label
	ItemNext                    // disabled label
	ItemConn                    // disabled label
	ItemWarnings                // disabled label
	ItemHelp                    // disabled label: where the log is (contracts §28.1.4)
	ItemNotice                  // disabled label, the last action's result
	ItemConnect                 // "Connect to a server…" / "Connecting to SERVER…", device only (contracts §28.4)
	ItemFolders                 // "Choose folders…", device only (contracts §28.4)
	ItemBackupNow               // device only
	ItemPause                   // "Pause backups" / "Resume backups", device only
	ItemRestore                 // "Restore files…", device only (contracts §28.4)
	ItemOpen                    // "Open bwf"
	ItemStartStop               // "Stop bwf" / "Start bwf", where the tray manages bwfd
	ItemNotify                  // checkbox "Notifications", device only, with a notifier (contracts §28.6)
	ItemAutostart               // checkbox "Start at login"
	ItemQuit                    // "Quit tray"
	NumItems
)

// IsLabel reports whether id is a label (shown disabled, never clicked).
func (id ItemID) IsLabel() bool { return id <= ItemNotice }

// IsCheckbox reports whether id is drawn as a checkbox.
func (id ItemID) IsCheckbox() bool { return id == ItemNotify || id == ItemAutostart }

// SeparatorBefore reports whether the backend draws a separator before id:
// the first action item and the first checkbox (contracts §28.0.1).
func (id ItemID) SeparatorBefore() bool { return id == ItemConnect || id == ItemNotify }

// Item is one menu item as shown.
type Item struct {
	Title                     string
	Enabled, Visible, Checked bool
}

// Model is everything the tray shows. It is comparable, so that the loop
// gives the backend a model only when it differs from the last one.
type Model struct {
	Icon    icons.State
	Tooltip string
	Items   [NumItems]Item
}

// Input is what Derive reads.
type Input struct {
	// Status is the last status; nil before the first answer and after
	// a failed poll (no stale status is shown).
	Status *localapi.Status
	// Alerts is a box's last alert list; nil when unknown.
	Alerts *localapi.AlertList
	// Err is the last poll's error; nil after a success.
	Err error
	// Role is the role of the last status ever received ("" if none),
	// so that a device's items do not vanish while bwfd is down.
	Role string
	Now  time.Time
	Loc  *time.Location // nil: time.Local
	// Notice is the last action's result, "" for none (§26.6).
	Notice string
	// Autostart is whether "Start at login" is on.
	Autostart bool
	// Control is the state of "Stop bwf" / "Start bwf".
	Control Control
	// Launch is what the launcher or the unit knows of why bwfd is not
	// running (contracts §28.1.2); the zero value without either.
	Launch LaunchState
	// LogHint says where to look: "Log: PATH" and so on (§28.1.4).
	LogHint string
	// Notifier: the tray can show notifications, so a device's menu has
	// "Notifications" (contracts §28.6.3); NotifyOn is whether they are on.
	Notifier, NotifyOn bool
	// StatusOnly: bwfd answers this account the status only (a system
	// install, not an administrator, contracts §35.4): the items that
	// need an administrator are hidden.
	StatusOnly bool
}

// Control is what the menu shows of the bwfd the tray manages (owner
// decision after M8): the one it starts (bwf-tray --start-bwfd) or the
// systemd user unit's.
type Control struct {
	// Shown: the tray manages bwfd, so the item is in the menu.
	Shown bool
	// Busy is "stopping" or "starting" while that runs, else "".
	Busy string
	// Stopped: the user stopped bwfd with the tray (until it answers
	// again or is started).
	Stopped bool
	// ByUnit: bwfd is run by the systemd user unit, not by the launcher.
	ByUnit bool
	// CanEnd: the tray can stop a bwfd that does not answer: the unit's
	// (systemctl stops a stuck one too), or the one the launcher started
	// and that still runs (it is ended). Not one started some other way.
	CanEnd bool
}

// offersStop reports whether the item is "Stop bwf" (else "Start bwf"):
// bwfd answers, or it runs without answering and the tray can stop it.
// Derive and App.startStop both use it, so the click does what the item
// says.
func offersStop(in Input) bool {
	if in.Err == nil && in.Status != nil {
		return true
	}
	return in.Err != nil && !in.Control.Stopped && in.Control.CanEnd && Classify(in.Err) == NotAnswering
}

// Fixed titles.
const (
	roleDevice     = "device" // Status.Role of a laptop (contracts §24.11.1)
	titleBackupNow = "Back up now"
	titlePause     = "Pause backups"
	titleResume    = "Resume backups"
	titleOpen      = "Open bwf"
	titleConnect   = "Connect to a server…"
	titleFolders   = "Choose folders…"
	titleRestore   = "Restore files…"
	titleStop      = "Stop bwf"
	titleStart     = "Start bwf"
	titleStopping  = "Stopping bwf…"
	titleStarting  = "Starting bwf…"
	headStopped    = "bwf is stopped: no backups run"
	helpStatusOnly = "Status only: an administrator of this computer manages bwf"
	titleNotify    = "Notifications"
	titleAutostart = "Start at login"
	titleQuit      = "Quit tray"
	maxNotice      = 120
)

// Pages the device's items open (contracts §28.4.1).
const (
	pageWelcome = "/welcome"
	pageConnect = "/welcome/connect"
	pageFolders = "/welcome/folders"
	pageRestore = "/snapshots"
)

// finishConnecting is ItemConnect's title while an enrolment is in
// progress (contracts §29: it opens the page that says so); a
// name cut with "…" does not get a second one.
func finishConnecting(box string) string {
	return "Connecting to " + strings.TrimSuffix(box, "…") + "…"
}

// Derive computes the model (contracts §26.5). It is pure.
func Derive(in Input) Model {
	if in.Loc == nil {
		in.Loc = time.Local
	}
	var m Model
	var last, next time.Time // for the tooltip
	device := in.Role == roleDevice
	reachable := in.Err == nil && in.Status != nil
	switch {
	case !reachable && in.Control.Shown && in.Control.Stopped:
		m.Icon = icons.Warning
		m.Items[ItemHeadline] = label(headStopped)
		if device {
			m.Items[ItemBackupNow] = Item{Title: titleBackupNow, Visible: true}
			m.Items[ItemPause] = Item{Title: titlePause, Visible: true}
			m.Items[ItemRestore] = Item{Title: titleRestore, Visible: true}
		}
	case !reachable:
		m.Icon = icons.Error
		head, detail := unreachableRows(in)
		m.Items[ItemHeadline] = label(head)
		if detail != "" {
			m.Items[ItemDetail] = label(detail)
		}
		if in.LogHint != "" {
			m.Items[ItemHelp] = label(cutStart(in.LogHint, maxDetail))
		}
		if device {
			m.Items[ItemBackupNow] = Item{Title: titleBackupNow, Visible: true}
			m.Items[ItemPause] = Item{Title: titlePause, Visible: true}
			m.Items[ItemRestore] = Item{Title: titleRestore, Visible: true}
		}
	case in.Status.Role == roleDevice && in.Status.Device != nil:
		last, next = deriveDevice(&m, in)
	default:
		last, next = deriveBox(&m, in)
	}
	if in.Notice != "" {
		m.Items[ItemNotice] = label(clean(in.Notice, maxNotice))
	}
	m.Items[ItemOpen] = Item{Title: titleOpen, Visible: true, Enabled: reachable}
	if c := in.Control; c.Shown {
		switch {
		case c.Busy == busyStopping:
			m.Items[ItemStartStop] = Item{Title: titleStopping, Visible: true}
		case c.Busy == busyStarting:
			m.Items[ItemStartStop] = Item{Title: titleStarting, Visible: true}
		case offersStop(in):
			m.Items[ItemStartStop] = Item{Title: titleStop, Visible: true, Enabled: true}
		default:
			m.Items[ItemStartStop] = Item{Title: titleStart, Visible: true, Enabled: true}
		}
	}
	if in.Notifier && device {
		m.Items[ItemNotify] = Item{Title: titleNotify, Visible: true, Enabled: true, Checked: in.NotifyOn}
	}
	if in.StatusOnly {
		// What needs an administrator (contracts §35.4, §35.9): every
		// action but the tray's own settings.
		for _, id := range []ItemID{ItemConnect, ItemFolders, ItemBackupNow, ItemPause, ItemRestore, ItemOpen, ItemStartStop} {
			m.Items[id] = Item{}
		}
		if reachable {
			m.Items[ItemHelp] = label(helpStatusOnly)
		}
	}
	m.Items[ItemAutostart] = Item{Title: titleAutostart, Visible: true, Enabled: true, Checked: in.Autostart}
	m.Items[ItemQuit] = Item{Title: titleQuit, Visible: true, Enabled: true}

	tip := "bwf: " + m.Items[ItemHeadline].Title
	if !last.IsZero() {
		tip += "; last backup " + when(last, in.Now, in.Loc)
	}
	if !next.IsZero() {
		tip += "; next " + when(next, in.Now, in.Loc)
	}
	m.Tooltip = cut(tip, maxTooltip)
	return m
}

// label is a shown, disabled item.
func label(title string) Item { return Item{Title: title, Visible: true} }

// unreachableRows are rows 1b to 1i of §26.5.3 and §26.5.4 (contracts
// §28.1.4): the headline and the detail line ("" hides it).
func unreachableRows(in Input) (head, detail string) {
	L := in.Launch
	reason := Classify(in.Err)
	switch {
	case L.Missing:
		return "bwf cannot start", "bwfd is not installed next to bwf-tray: install bwf again"
	case L.Fatal:
		return "bwf cannot start", clean(L.Failure, maxDetail)
	case reason == NotRunning && L.Failure != "":
		return "bwfd stopped", clean(L.Failure, maxDetail)
	case reason == NotRunning && in.Control.Shown:
		if in.Control.ByUnit {
			return "bwfd is not running", "Choose Start bwf to start it"
		}
		return "bwfd is not running", "Starting it again…"
	case reason == NotRunning:
		return "bwfd is not running", "Start bwfd; this menu updates when it runs"
	case reason == NoPermission:
		return "bwf may not use this bwfd", "Permission denied on its socket: run bwf doctor in a terminal"
	case reason == NotAnswering:
		switch {
		case in.Control.Shown && in.Control.CanEnd:
			return "bwfd runs but does not answer", "It may be busy or stuck: choose Stop bwf, then Start bwf"
		case in.Control.Shown:
			// Not the launcher's child: the tray cannot end it.
			return "bwfd runs but does not answer", "It may be stuck: end bwfd in Task Manager or Activity Monitor; bwf then starts it again"
		}
		return "bwfd runs but does not answer", "It may be busy or stuck: restart bwfd"
	}
	if in.Err == nil {
		return "bwfd does not answer", ""
	}
	return "bwfd does not answer", clean(in.Err.Error(), maxDetail)
}

// deriveDevice fills a device's model (§26.5.3) and returns the times
// for the tooltip.
func deriveDevice(m *Model, in Input) (last, next time.Time) {
	dv := in.Status.Device
	L, R, B, W := dv.Link.State, dv.Run, dv.Box, dv.Warnings
	if L == "" {
		L = "none"
	}
	box := clean(dv.Link.BoxName, maxName)
	if box == "" {
		box = clean(B.Name, maxName)
	}
	if box == "" {
		box = "your server"
	}
	var head string
	m.Icon = icons.OK
	switch {
	case L == "none":
		m.Icon, head = icons.Error, "Not connected to a server yet"
	case L == "revoked":
		m.Icon, head = icons.Error, "Removed from "+box
	case L == "confirm_needed" || L == "waiting_box":
		m.Icon, head = icons.Busy, "Connecting to "+box
	case slices.ContainsFunc(W, func(w localapi.Warning) bool { return w.Code == "box_confirm" }):
		// The box's owner has not confirmed this laptop (contracts §29.12).
		m.Icon, head = icons.Warning, "Waiting for "+box+" to confirm this computer"
	case R.State == "running":
		m.Icon, head = icons.Busy, backingUp(R.Progress)
	case R.State == "unavailable":
		m.Icon, head = icons.Error, "Cannot back up: "+clean(R.LastError, maxText)
	case R.LastError != "":
		m.Icon, head = icons.Error, "Last backup failed"
	case dv.Paused:
		m.Icon, head = icons.Warning, "Backups paused"
	case len(W) > 0:
		m.Icon, head = icons.Warning, plural(len(W), "warning")
	case R.State == "waiting":
		head = "Waiting for " + box
	case R.LastSuccessAt.IsZero():
		head = "No backup yet"
	default:
		head = "Backups are up to date"
	}
	m.Items[ItemHeadline] = label(head)
	m.Items[ItemWarnings] = label(warningsLine(W))

	active := L == "active"
	// The backup's progress, or how long the box has been away
	// (contracts §28.5.5, rows 5 and 10).
	switch {
	case !active:
	case R.State == "running" && R.Progress != nil:
		detail := localapi.ProgressFiles(*R.Progress)
		if left := localapi.ProgressLeft(*R.Progress); left != "" {
			detail += ", " + left
		}
		m.Items[ItemDetail] = label(detail)
	case R.State == "waiting" && !B.LastSeenAt.IsZero():
		m.Items[ItemDetail] = label(box + " not reachable since " + when(B.LastSeenAt, in.Now, in.Loc))
	case R.State == "waiting":
		m.Items[ItemDetail] = label(box + " has not been reachable yet")
	}
	pause := titlePause
	if dv.Paused {
		pause = titleResume
	}
	m.Items[ItemBackupNow] = Item{Title: titleBackupNow, Visible: true, Enabled: active && R.State != "running"}
	m.Items[ItemPause] = Item{Title: pause, Visible: true, Enabled: active}
	// The items that lead to a page (contracts §28.4.1).
	switch {
	case L == "none":
		m.Items[ItemConnect] = Item{Title: titleConnect, Visible: true, Enabled: true}
	case L == "confirm_needed" || L == "waiting_box":
		m.Items[ItemConnect] = Item{Title: finishConnecting(box), Visible: true, Enabled: true}
	case active:
		if len(dv.Sources) == 0 {
			m.Items[ItemFolders] = Item{Title: titleFolders, Visible: true, Enabled: true}
		}
		m.Items[ItemRestore] = Item{Title: titleRestore, Visible: true, Enabled: true}
	}
	if L == "none" || L == "revoked" {
		return time.Time{}, time.Time{}
	}

	lastText := "never"
	if !R.LastSuccessAt.IsZero() {
		last = R.LastSuccessAt
		lastText = when(last, in.Now, in.Loc)
	}
	m.Items[ItemLast] = label("Last backup: " + lastText)
	switch {
	case dv.Paused:
		m.Items[ItemNext] = label("Next backup: paused (Back up now still works)")
	case R.State == "waiting":
		m.Items[ItemNext] = label("Next backup: when " + box + " is reachable")
	case !R.NextRunAt.IsZero():
		next = R.NextRunAt
		m.Items[ItemNext] = label("Next backup: " + when(next, in.Now, in.Loc))
	}
	conn := box + ": not connected"
	switch B.Connection {
	case "connected":
		conn = box + ": connected"
	case "connecting":
		conn = box + ": connecting"
	default:
		if !B.LastSeenAt.IsZero() {
			conn += " (last seen " + when(B.LastSeenAt, in.Now, in.Loc) + ")"
		}
	}
	m.Items[ItemConn] = label(conn)
	return last, next
}

// backingUp is a running backup's headline: "Backing up: 2.1 GB of 8.4
// GB", "Backing up: 2.1 GB so far" while the total is not known, and
// "Backing up now" before the first progress (contracts §28.5.5).
func backingUp(p *localapi.RunProgress) string {
	if p == nil {
		return "Backing up now"
	}
	return "Backing up: " + localapi.ProgressBytes(*p)
}

// warningsLine is ItemWarnings for warnings alone.
func warningsLine(w []localapi.Warning) string {
	switch len(w) {
	case 0:
		return "No warnings"
	case 1:
		return "Warning: " + clean(w[0].Message, maxText)
	}
	return plural(len(w), "warning") + ": open bwf to see them"
}

// isBoxSet: a box's own set (source "box", or "" from an older daemon).
func isBoxSet(s localapi.Set) bool { return s.Source == "box" || s.Source == "" }

// deriveBox fills a box's model (§26.5.4).
func deriveBox(m *Model, in Input) (last, next time.Time) {
	st := in.Status
	var sets []localapi.Set
	for _, s := range st.Sets {
		if isBoxSet(s) {
			sets = append(sets, s)
		}
	}
	slices.SortStableFunc(sets, func(a, b localapi.Set) int { return strings.Compare(a.Label, b.Label) })

	warnings := slices.Clone(st.Warnings)
	for _, s := range st.Sets {
		warnings = append(warnings, s.Warnings...)
	}
	for _, p := range st.Partners {
		warnings = append(warnings, p.Warnings...)
	}
	for _, d := range st.Devices {
		warnings = append(warnings, d.Warnings...)
	}
	alerts := -1 // unknown
	if in.Alerts != nil {
		alerts = len(in.Alerts.Active)
	}

	var running, failed []localapi.Set
	for _, s := range sets {
		if s.Run.State == "running" {
			running = append(running, s)
		}
		if s.Run.State == "unavailable" || s.Run.LastError != "" {
			failed = append(failed, s)
		}
		if s.Run.LastSuccessAt.After(last) {
			last = s.Run.LastSuccessAt
		}
		if !s.Paused && !s.Run.NextRunAt.IsZero() && (next.IsZero() || s.Run.NextRunAt.Before(next)) {
			next = s.Run.NextRunAt
		}
	}

	var head string
	m.Icon = icons.OK
	switch {
	case len(running) > 0:
		s := running[0]
		m.Icon = icons.Busy
		if op := s.Run.Operation; (op == "" || op == "backup") && s.Run.Progress != nil {
			head = "Backing up " + clean(s.Label, maxName) + ": " + localapi.ProgressBytes(*s.Run.Progress)
		} else if op == "" || op == "backup" {
			head = "Backing up now (" + clean(s.Label, maxName) + ")"
		} else {
			head = "Working on " + clean(s.Label, maxName) + " (" + clean(op, maxName) + ")"
		}
	case len(failed) > 0:
		m.Icon, head = icons.Error, "Backup of "+clean(failed[0].Label, maxName)+" failed"
		if len(failed) > 1 {
			head += " and " + strconv.Itoa(len(failed)-1) + " more"
		}
	case alerts > 0:
		m.Icon, head = icons.Warning, plural(alerts, "alert")
	case len(warnings) > 0:
		m.Icon, head = icons.Warning, plural(len(warnings), "warning")
	case len(sets) == 0:
		head = "No backup sets on this server"
	default:
		head = "Backups are up to date"
	}
	m.Items[ItemHeadline] = label(head)

	if len(sets) > 0 {
		lastText := "never"
		if !last.IsZero() {
			lastText = when(last, in.Now, in.Loc)
		}
		m.Items[ItemLast] = label("Last backup: " + lastText)
	}
	if !next.IsZero() {
		m.Items[ItemNext] = label("Next backup: " + when(next, in.Now, in.Loc))
	}
	total, connected := 0, 0
	for _, p := range st.Partners {
		if p.Status == localapi.StatusActive {
			total++
			if p.Connection == "connected" {
				connected++
			}
		}
	}
	if total > 0 {
		m.Items[ItemConn] = label("Friends: " + strconv.Itoa(connected) + " of " + strconv.Itoa(total) + " connected")
	}

	var line string
	switch {
	case alerts == 1 && len(warnings) == 0:
		line = "Alert: " + clean(in.Alerts.Active[0].Message, maxText)
	case alerts > 0:
		line = plural(alerts, "alert") + ", " + plural(len(warnings), "warning") + ": open bwf to see them"
	default:
		line = warningsLine(warnings)
		if alerts < 0 {
			line += " (alerts unknown)"
		}
	}
	m.Items[ItemWarnings] = label(line)
	// No "Back up now" or pause on a box (§26.5.4): hidden.
	return last, next
}
