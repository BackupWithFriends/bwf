package daemon

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/diskfree"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// bwf doctor (contracts §28.7): GET /v1/doctor answers the checklist from
// what the daemon knows. It makes no network probe: it reads the
// connection state, the last discovery and the web server's own report.

// doctorDeadline is how long a folder or disk check may take (contracts
// §28.7.2). The whole call stays within three seconds.
const doctorDeadline = 2 * time.Second

// doctorBoxFailAfter is how long a box may be out of reach before the
// check fails rather than warns.
const doctorBoxFailAfter = 24 * time.Hour

func (d *Daemon) handleDoctor(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return d.doctor(), nil
}

// doctorSlow runs the folder and disk checks, which touch the file
// system, together and under doctorDeadline; a check that has not
// finished is a warning.
type doctorSlow struct {
	folders func() (missing []string, total int)
	disk    func() localapi.DoctorCheck
}

// within runs f for at most doctorDeadline; ok is false when it did not
// finish. A stuck call is left behind: it holds nothing the daemon needs.
func within[T any](f func() T) (v T, ok bool) {
	ch := make(chan T, 1)
	go func() { ch <- f() }()
	t := time.NewTimer(doctorDeadline)
	defer t.Stop()
	select {
	case v = <-ch:
		return v, true
	case <-t.C:
		return v, false
	}
}

func (d *Daemon) doctorStatFn() func(string) error {
	if d.doctorStat != nil {
		return d.doctorStat
	}
	return func(p string) error { _, err := os.Stat(p); return err }
}

func (d *Daemon) doctorFreeFn() func(string) (uint64, uint64, error) {
	if d.doctorFree != nil {
		return d.doctorFree
	}
	return diskfree.Free
}

// missingFolders is the sources that do not exist (any stat error but
// "does not exist" counts as present: the folder may exist and be
// unreadable to this check).
func (d *Daemon) missingFolders(sources []string) []string {
	stat := d.doctorStatFn()
	var missing []string
	for _, s := range sources {
		if err := stat(s); err != nil && os.IsNotExist(err) {
			missing = append(missing, s)
		}
	}
	return missing
}

func (d *Daemon) doctor() localapi.Doctor {
	st := d.store.Get()
	out := localapi.Doctor{Role: roleName(st), DataDir: d.cfg.DataDir, Checks: []localapi.DoctorCheck{}}
	add := func(c localapi.DoctorCheck) { out.Checks = append(out.Checks, c) }

	// The file system checks run while the others are made.
	var sources []string
	if st.IsDevice() {
		if st.Device != nil {
			sources = st.Device.Sources
		}
	} else {
		for _, b := range st.Sets {
			if b.Source != state.SetSourceDevice {
				sources = append(sources, b.Sources...)
			}
		}
	}
	type foldersRes struct{ missing []string }
	var wg sync.WaitGroup
	var fres foldersRes
	var fok, dok bool
	var disk localapi.DoctorCheck
	wg.Add(2)
	go func() {
		defer wg.Done()
		fres, fok = within(func() foldersRes { return foldersRes{d.missingFolders(sources)} })
	}()
	go func() {
		defer wg.Done()
		disk, dok = within(func() localapi.DoctorCheck {
			free, total, err := d.doctorFreeFn()(d.cfg.DataDir)
			if err != nil {
				return localapi.DoctorCheck{ID: localapi.DoctorDisk, Status: localapi.DoctorWarn,
					Message: "Could not check the free space on the disk of " + d.cfg.DataDir + ": " + err.Error()}
			}
			return localapi.DoctorDiskCheck(d.cfg.DataDir, free, total)
		})
	}()

	rs, _ := d.resticStatus()
	add(localapi.DoctorResticCheck(rs))
	if st.IsDevice() {
		ds := d.deviceSelf()
		add(d.doctorLink(ds))
		add(d.doctorBox(ds))
		add(d.doctorRendezvous(st))
		wg.Wait()
		add(doctorFolders(sources, fres.missing, fok, "No folders chosen",
			"Run bwf backup to see the suggested folders, then: bwf backup edit --suggested"))
		add(d.doctorDeviceBackup(ds))
	} else {
		for _, c := range d.doctorFriends(st) {
			add(c)
		}
		for _, c := range d.doctorDevices(st) {
			add(c)
		}
		add(d.doctorRendezvous(st))
		wg.Wait()
		add(doctorFolders(sources, fres.missing, fok, "No backup sets", "bwf set create"))
		add(d.doctorBoxBackup(st))
		for _, c := range d.doctorCopies(st) {
			add(c)
		}
	}
	add(d.doctorWeb())
	for _, c := range d.doctorSystem(sources) {
		add(c)
	}
	if !dok {
		disk = localapi.DoctorCheck{ID: localapi.DoctorDisk, Status: localapi.DoctorWarn, Message: "Could not check in time"}
	}
	add(disk)
	return out
}

// doctorLink is the device's "link" check.
func (d *Daemon) doctorLink(ds localapi.DeviceSelf) localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorLink}
	box := ds.Link.BoxName
	if box == "" {
		box = "the server"
	}
	switch ds.Link.State {
	case localapi.LinkActive:
		c.Status, c.Message = localapi.DoctorOK, "Connected to "+box
	case localapi.LinkConfirmNeeded, localapi.LinkWaitingBox:
		c.Status, c.Message = localapi.DoctorTodo, "Connecting to "+box
		c.Fix = "It connects as soon as " + box + " is online. If it does not, ask the server for a new code and start again: bwf connect --cancel"
	case localapi.LinkRevoked:
		c.Status, c.Message = localapi.DoctorFail, box+" removed this computer"
		c.Fix = "Ask for a new code, then: bwf connect --forget and bwf connect CODE"
	default:
		c.Status, c.Message = localapi.DoctorTodo, "Not connected to a server yet"
		c.Fix = "Ask your server for a connection code, then run: bwf connect CODE (or choose Connect to a server… in the tray)"
	}
	return c
}

const boxUnreachableFix = "Check that %s is switched on and online. bwf diagnose shows this computer's network."

// doctorBox is the device's "box" check: how the box is reached.
func (d *Daemon) doctorBox(ds localapi.DeviceSelf) localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorBox}
	if ds.Link.State != localapi.LinkActive {
		c.Status, c.Message = localapi.DoctorSkip, "Not checked: not connected to a server yet"
		return c
	}
	name := ds.Box.Name
	if ds.Box.Connection == localapi.BoxConnected {
		c.Status = localapi.DoctorOK
		c.Message = name + " is reachable"
		if ds.Box.Endpoint != "" {
			c.Message += " over " + howReached(ds.Box.Endpoint, onLinkPrefixes()) + " at " + ds.Box.Endpoint
		}
		return c
	}
	c.Status = localapi.DoctorWarn
	seen := ds.Box.LastSeenAt
	base := seen
	if base.IsZero() {
		base = ds.Link.CreatedAt
	}
	if base.IsZero() || d.now().Sub(base) > doctorBoxFailAfter {
		c.Status = localapi.DoctorFail
	}
	why := ds.Box.LastError
	if why == "" {
		why = "it has not answered"
	}
	c.Message = name + " is not reachable: " + strings.TrimSuffix(why, ".")
	c.Fix = fmt.Sprintf(boxUnreachableFix, name)
	c.At = seen
	return c
}

// doctorRendezvous reads the last discovery. A device with no link has no
// rendezvous yet.
func (d *Daemon) doctorRendezvous(st *state.State) localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorRendezvous}
	if st.IsDevice() && st.DeviceLink == nil {
		c.Status, c.Message = localapi.DoctorSkip, "Not checked: not connected to a server yet"
		return c
	}
	addr, _, err := d.rendezvous()
	if err != nil {
		c.Status, c.Message = localapi.DoctorWarn, "The meeting point is not usable: "+err.Error()
		c.Fix = "Check this computer's internet connection; bwf diagnose checks again"
		return c
	}
	d.net.mu.Lock()
	seenAddr, rvErr, infoErr := d.net.rvAddr, d.net.rvErr, d.net.infoErr
	d.net.mu.Unlock()
	switch {
	case seenAddr != addr.String():
		c.Status, c.Message = localapi.DoctorSkip, "Not checked yet: bwf has not asked the meeting point "+addr.HostPort()+" yet"
	case rvErr != "" || infoErr != "":
		why := rvErr
		if why == "" {
			why = infoErr
		}
		c.Status = localapi.DoctorWarn
		c.Message = fmt.Sprintf("The meeting point %s is not usable: %s", addr.HostPort(), strings.TrimSuffix(why, "."))
		c.Fix = "Check this computer's internet connection; bwf diagnose checks again"
	default:
		c.Status, c.Message = localapi.DoctorOK, fmt.Sprintf("The meeting point %s is reachable", addr.HostPort())
	}
	return c
}

// doctorFolders is the "folders" check for either role.
func doctorFolders(sources, missing []string, finished bool, noneMsg, noneFix string) localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorFolders}
	switch {
	case len(sources) == 0:
		c.Status, c.Message, c.Fix = localapi.DoctorTodo, noneMsg, noneFix
	case !finished:
		c.Status, c.Message = localapi.DoctorWarn, "Could not check in time"
	case len(missing) > 0:
		c.Status, c.Message = localapi.DoctorWarn, localapi.DoctorMissingText(missing)
		c.Fix = "Create them, or change the list: bwf backup edit --source …"
	default:
		word := "folders"
		if len(sources) == 1 {
			word = "folder"
		}
		c.Status, c.Message = localapi.DoctorOK, fmt.Sprintf("%d %s, all present", len(sources), word)
	}
	return c
}

// doctorDeviceBackup is the device's "last_backup" check.
func (d *Daemon) doctorDeviceBackup(ds localapi.DeviceSelf) localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorLastBackup}
	if ds.Link.State != localapi.LinkActive || len(ds.Sources) == 0 {
		c.Status, c.Message = localapi.DoctorSkip, "Not checked: nothing to back up yet"
		return c
	}
	r := ds.Run
	days := 7
	d.dev.mu.Lock()
	if d.dev.oldDays > 0 {
		days = d.dev.oldDays
	}
	d.dev.mu.Unlock()
	switch {
	case r.LastError != "":
		c.Status, c.Message = localapi.DoctorFail, "The last backup failed: "+r.LastError
		c.Fix = "bwf backup now --wait tries again; bwf backup history shows earlier runs"
		c.At = r.LastRunAt
	case r.LastSuccessAt.IsZero():
		c.Status, c.Message, c.Fix = localapi.DoctorTodo, "No backup yet", "bwf backup now"
		c.Fixes = []localapi.DoctorFix{{Action: localapi.DoctorFixFirstBackup, Question: "Start the first backup now?"}}
	case d.now().Sub(r.LastSuccessAt) > time.Duration(days)*24*time.Hour:
		c.Status, c.Message = localapi.DoctorWarn, fmt.Sprintf("No backup for more than %d days", days)
		c.Fix = fmt.Sprintf(boxUnreachableFix, ds.Box.Name)
		c.At = r.LastSuccessAt
	default:
		c.Status, c.Message, c.At = localapi.DoctorOK, "Last backup", r.LastSuccessAt
	}
	return c
}

// doctorFriends is one check per active friend, or one "No friends yet".
func (d *Daemon) doctorFriends(st *state.State) []localapi.DoctorCheck {
	var out []localapi.DoctorCheck
	for _, p := range st.Pairings {
		info := d.partnerInfo(st, p)
		if info.Status != localapi.StatusActive {
			continue
		}
		c := localapi.DoctorCheck{ID: localapi.DoctorFriends}
		if info.Connection == localapi.Connected {
			c.Status, c.Message = localapi.DoctorOK, info.Name+" is reachable"
			if info.Endpoint != "" {
				c.Message += " over " + howReached(info.Endpoint, onLinkPrefixes()) + " at " + info.Endpoint
			}
		} else {
			c.Status = localapi.DoctorWarn
			c.Message = d.partnerNotConnected(p, info)
			if c.Message == "" {
				c.Message = info.Name + " is not connected"
			}
			c.Fix = "bwf diagnose shows this computer's network and each friend's connection"
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		out = append(out, localapi.DoctorCheck{ID: localapi.DoctorFriends, Status: localapi.DoctorTodo,
			Message: "No friends yet", Fix: "bwf invite"})
	}
	return out
}

// doctorDevices is a box's "devices" checks: one warning for each device
// that joined in the last 7 days and whose notice the owner has not
// dismissed (contracts §29); none otherwise.
func (d *Daemon) doctorDevices(st *state.State) []localapi.DoctorCheck {
	var out []localapi.DoctorCheck
	now := d.now()
	for _, dv := range st.Devices {
		if dv.ConfirmNeeded {
			label := dv.Name
			if b, ok := st.BackupSet(dv.SetID); ok {
				label = b.Label
			}
			out = append(out, localapi.DoctorCheck{ID: localapi.DoctorDevices, Status: localapi.DoctorTodo,
				Message: fmt.Sprintf("%s (%s/%s) waits for your confirmation to continue the set %s", dv.Name, dv.OS, dv.Arch, label),
				Fix: fmt.Sprintf("If it is yours: bwf client confirm %q. If not: bwf client revoke %q. Unconfirmed, it is removed on %s",
					dv.Name, dv.Name, fmtDate(dv.ConfirmBy())),
				At: dv.EnrolledAt})
			continue
		}
		if !dv.JoinNotice(now) {
			continue
		}
		out = append(out, localapi.DoctorCheck{ID: localapi.DoctorDevices, Status: localapi.DoctorWarn,
			Message: fmt.Sprintf("%s (%s/%s) joined this server with its connection code", dv.Name, dv.OS, dv.Arch),
			Fix:     fmt.Sprintf("Not yours? Remove it: bwf client revoke %q. Yours? Hide this: bwf client dismiss %q", dv.Name, dv.Name),
			At:      dv.EnrolledAt})
	}
	return out
}

// doctorBoxBackup is a box's "last_backup" check: the worst of its own
// sets.
func (d *Daemon) doctorBoxBackup(st *state.State) localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorLastBackup}
	var sets []localapi.Set
	for _, s := range d.setsOf(st) {
		if s.Source != state.SetSourceDevice {
			sets = append(sets, s)
		}
	}
	if len(sets) == 0 {
		c.Status, c.Message = localapi.DoctorSkip, "Not checked: nothing to back up yet"
		return c
	}
	maxAge := state.DefaultSnapshotMaxAge
	if a := st.Settings.Alerts; a.SnapshotMaxAge > 0 {
		maxAge = a.SnapshotMaxAge
	}
	var failed, never, old *localapi.Set
	var neverAll []localapi.DoctorFix
	var newest time.Time
	for i := range sets {
		s := &sets[i]
		switch {
		case s.Run.LastError != "":
			if failed == nil {
				failed = s
			}
		case s.Paused:
		case s.Run.LastSuccessAt.IsZero():
			if never == nil {
				never = s
			}
			neverAll = append(neverAll, localapi.DoctorFix{Action: localapi.DoctorFixFirstBackup, SetID: s.ID,
				Question: "Start the first backup of " + s.Label + " now?"})
		case d.now().Sub(s.Run.LastSuccessAt) > maxAge:
			if old == nil || s.Run.LastSuccessAt.Before(old.Run.LastSuccessAt) {
				old = s
			}
		}
		if s.Run.LastSuccessAt.After(newest) {
			newest = s.Run.LastSuccessAt
		}
	}
	switch {
	case failed != nil:
		c.Status, c.Message = localapi.DoctorFail, "The last backup of "+failed.Label+" failed: "+failed.Run.LastError
		c.Fix = "bwf set run \"" + failed.Label + "\" tries again; bwf set show \"" + failed.Label + "\" has the details"
		c.At = failed.Run.LastRunAt
	case never != nil:
		c.Status, c.Message = localapi.DoctorTodo, "No backup of "+never.Label+" yet"
		c.Fix = "bwf set run \"" + never.Label + "\""
		c.Fixes = neverAll
	case old != nil:
		c.Status = localapi.DoctorWarn
		c.Message = fmt.Sprintf("No backup of %s for more than %d days", old.Label, int(maxAge/(24*time.Hour)))
		c.Fix = "bwf set run \"" + old.Label + "\" tries again; bwf diagnose shows this computer's network"
		c.At = old.Run.LastSuccessAt
	default:
		c.Status, c.Message, c.At = localapi.DoctorOK, "Last backup", newest
	}
	return c
}

// doctorCopies is a box's "copies" checks: one warning for each copy of a
// set to a friend whose last round failed (it is retried with back-off;
// the fix retries now). None when no copy is stuck. States that need the
// owner's decision (the friend's box is full, it refuses more sets, it
// cannot store sets, a damaged copy) are not offered a fix.
func (d *Daemon) doctorCopies(st *state.State) []localapi.DoctorCheck {
	var out []localapi.DoctorCheck
	for _, s := range d.setsOf(st) {
		if s.Paused {
			continue
		}
		for _, dest := range s.Destinations {
			if dest.Mirror.State != localapi.MirrorError {
				continue
			}
			msg := "The copy of " + s.Label + " to " + dest.Partner + " is stuck"
			if e := dest.Mirror.LastError; e != "" {
				msg += ": " + e
			}
			out = append(out, localapi.DoctorCheck{ID: localapi.DoctorCopies, Status: localapi.DoctorWarn, Message: msg,
				Fix: "bwf doctor --fix asks for another try now; bwf set show \"" + s.Label + "\" has the details",
				At:  dest.Mirror.LastRoundAt,
				Fixes: []localapi.DoctorFix{{Action: localapi.DoctorFixRetryCopy, SetID: s.ID,
					Question: "Retry the copy of " + s.Label + " to " + dest.Partner + " now?"}}})
		}
	}
	return out
}

// doctorWeb is the daemon's half of the "web" check: whether it serves
// the pages. The client then asks the page itself.
func (d *Daemon) doctorWeb() localapi.DoctorCheck {
	c := localapi.DoctorCheck{ID: localapi.DoctorWeb}
	ws := d.webStatus()
	switch {
	case !ws.Enabled:
		c.Status, c.Message = localapi.DoctorSkip, "The web pages are off"
	case ws.Error != "":
		c.Status, c.Message = localapi.DoctorFail, "The web pages are not listening: "+ws.Error
		c.Fix = "Choose another address: bwf settings --web-listen 127.0.0.1:PORT, then restart bwf"
	case len(ws.Addresses) == 0:
		c.Status, c.Message = localapi.DoctorFail, "The web pages are not listening yet"
		c.Fix = "Wait a moment and try again; if it stays so, restart bwf"
	default:
		c.Status, c.Message = localapi.DoctorOK, "bwf's pages are served at "+localapi.WebPlainAddress(ws)
	}
	return c
}

// partnerNotConnected is why a friend is not connected, in the words of
// bwf diagnose.
func (d *Daemon) partnerNotConnected(p state.Pairing, info localapi.Partner) string {
	switch info.Connection {
	case localapi.Connecting:
		return fmt.Sprintf("Connecting to %s; the connection check is still running.", p.Name())
	}
	if m := d.managerFor(p.ID); m != nil {
		if _, _, verr, _ := m.healthSnapshot(); verr != "" {
			return verr + "."
		}
		return m.notConnectedMessage()
	}
	return info.LastError
}

// howReached says how a connected endpoint is reached (contracts
// §28.7.3). bwf has no relay: a loopback, private (RFC 1918 or ULA) or
// link-local address is "your local network", any other address (also a
// carrier-grade NAT one) "the internet (direct connection)".
func howReached(endpoint string, onLink []netip.Prefix) string {
	ap, err := netip.ParseAddrPort(endpoint)
	if err != nil {
		return "the internet (direct connection)"
	}
	a := ap.Addr().Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() {
		return "your local network"
	}
	// A public address on one of this computer's own networks (the
	// home's IPv6 /64, or this computer itself) is the local network too.
	for _, p := range onLink {
		if p.Bits() > 0 && p.Contains(a) {
			return "your local network"
		}
	}
	return "the internet (direct connection)"
}

// onLinkPrefixes lists the networks of this computer's interfaces, for
// howReached. A variable so that tests control it.
var onLinkPrefixes = func() []netip.Prefix {
	ifas, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, ifa := range ifas {
		if p, err := netip.ParsePrefix(ifa.String()); err == nil {
			out = append(out, netip.PrefixFrom(p.Addr().Unmap(), p.Bits()).Masked())
		}
	}
	return out
}
