package localapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// bwf doctor (contracts §28.7): an ordered checklist, each line OK or the
// problem with its fix. The daemon makes the checks it can (GET
// /v1/doctor); the client adds those only it can make (is bwfd running,
// does its web page answer).

// Doctor check statuses.
const (
	DoctorOK   = "ok"
	DoctorTodo = "todo" // not set up yet; the fix says the next step
	DoctorWarn = "warn"
	DoctorFail = "fail"
	DoctorSkip = "skip"
)

// Doctor check IDs, in the order of the checklist (contracts §28.7.1).
const (
	DoctorBwfd       = "bwfd"
	DoctorRestic     = "restic"
	DoctorLink       = "link"
	DoctorBox        = "box"
	DoctorFriends    = "friends"
	DoctorDevices    = "devices" // box: a device joined (contracts §29)
	DoctorRendezvous = "rendezvous"
	DoctorFolders    = "folders"
	DoctorLastBackup = "last_backup"
	DoctorCopies     = "copies" // box: a copy to a friend is stuck (contracts §28.12)
	DoctorWeb        = "web"
	DoctorDisk       = "disk"
	// A system install (contracts §35.8): bwf adds the service, the
	// firewall rule and, on a server, sleep; bwfd the data folder's
	// protection and, on macOS, Full Disk Access.
	DoctorService        = "service"
	DoctorFirewall       = "firewall"
	DoctorSleep          = "sleep"
	DoctorProtection     = "protection"
	DoctorFullDiskAccess = "full_disk_access"
)

// Disk space limits (contracts §28.7.1): warn below 5 GB or 5 % of the
// disk, fail below 1 GB.
const (
	DoctorDiskWarnBytes = 5_000_000_000
	DoctorDiskFailBytes = 1_000_000_000
)

// DoctorCheck is one line of the checklist.
type DoctorCheck struct {
	ID     string `json:"id"`
	Status string `json:"status"` // ok | todo | warn | fail | skip
	// Message is one or two sentences with no time in it.
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
	// At is a time the clients show after the message.
	At time.Time `json:"at,omitzero"`
	// Fixes are the safe fixes bwf doctor --fix can make for this finding
	// (contracts §28.12); none for most.
	Fixes []DoctorFix `json:"fixes,omitempty"`
}

// The fixes bwf doctor --fix can make (contracts §28.12). Each is one
// existing local API action; none restarts bwfd, changes a firewall or
// deletes anything.
const (
	// DoctorFixFirstBackup starts the first backup of a set (POST
	// /v1/sets/{id}/run) or, on a client, POST /v1/device/run (SetID "").
	DoctorFixFirstBackup = "first_backup"
	// DoctorFixRetryCopy asks for a round of a copy to a friend that
	// failed, now (POST /v1/sets/{id}/copy/retry; no backup is made).
	DoctorFixRetryCopy = "retry_copy"
)

// DoctorFix is one automatic fix of a finding.
type DoctorFix struct {
	Action string `json:"action"`
	// SetID is the backup set the action is for ("" on a client).
	SetID string `json:"set_id,omitempty"`
	// Question is what bwf asks before it makes the fix.
	Question string `json:"question"`
}

// DoctorFixResult is what bwf doctor --fix --json says of one fix.
type DoctorFixResult struct {
	Action  string `json:"action"`
	SetID   string `json:"set_id,omitempty"`
	Done    bool   `json:"done"`
	Message string `json:"message"`
}

// Doctor is the answer to GET /v1/doctor.
type Doctor struct {
	Role    string `json:"role"`
	DataDir string `json:"data_dir"`
	// Checks is never null; in the order of the checklist, without bwfd.
	Checks []DoctorCheck `json:"checks"`
}

// DoctorReport is bwf doctor --json.
type DoctorReport struct {
	// Role is "" when bwfd does not answer and the state cannot be read.
	Role    string        `json:"role"`
	DataDir string        `json:"data_dir"`
	Socket  string        `json:"socket"`
	Checks  []DoctorCheck `json:"checks"`
	Failed  int           `json:"failed"`
	// Fixed is what bwf doctor --fix did, one entry for each fix it was
	// allowed to make.
	Fixed []DoctorFixResult `json:"fixed,omitempty"`
}

// Doctor calls GET /v1/doctor.
func (c *Client) Doctor(ctx context.Context) (Doctor, error) {
	var d Doctor
	err := c.do(ctx, http.MethodGet, "/v1/doctor", nil, &d)
	if d.Checks == nil {
		d.Checks = []DoctorCheck{}
	}
	return d, err
}

// DoctorWord is the word a status is printed as.
func DoctorWord(status string) string {
	switch status {
	case DoctorOK:
		return "OK"
	case DoctorTodo:
		return "TODO"
	case DoctorWarn:
		return "WARN"
	case DoctorFail:
		return "FAIL"
	case DoctorSkip:
		return "SKIP"
	}
	return strings.ToUpper(status)
}

// ShowsTime reports whether the clients write " (WHEN)" after the
// message: when At is set, and for an unreachable box that was never
// seen, where WHEN is "never" (contracts §28.7.2).
func (c DoctorCheck) ShowsTime() bool {
	if !c.At.IsZero() {
		return true
	}
	return c.ID == DoctorBox && (c.Status == DoctorWarn || c.Status == DoctorFail)
}

// DoctorResticCheck is the "restic" check for a ResticStatus, whoever
// found it (the daemon, or bwf when bwfd does not run).
func DoctorResticCheck(rs ResticStatus) DoctorCheck {
	if !rs.Available {
		why := rs.Error
		if why == "" {
			why = "it was not found"
		}
		return DoctorCheck{ID: DoctorRestic, Status: DoctorFail,
			Message: "restic is not available: " + strings.TrimSpace(why),
			Fix:     "Install bwf again (restic comes with it), or set BWF_RESTIC to restic 0.18 or newer"}
	}
	msg := "restic " + rs.Version
	switch rs.Source {
	case "bundled":
		msg += " (bundled)"
	case "env":
		msg += " (BWF_RESTIC)"
	case "flag":
		msg += " (--restic)"
	case "path":
		msg += " (PATH)"
	}
	if rs.Path != "" {
		msg += " at " + rs.Path
	}
	return DoctorCheck{ID: DoctorRestic, Status: DoctorOK, Message: msg}
}

// DoctorDiskCheck is the "disk" check for the free and total bytes of the
// disk holding dataDir.
func DoctorDiskCheck(dataDir string, free, total uint64) DoctorCheck {
	msg := FormatQuota(free) + " free on the disk of " + dataDir
	switch {
	case free < DoctorDiskFailBytes:
		return DoctorCheck{ID: DoctorDisk, Status: DoctorFail,
			Message: "Only " + msg, Fix: "Free some space: restic's cache and bwf's state live there"}
	case free < DoctorDiskWarnBytes || (total > 0 && free < total/20):
		return DoctorCheck{ID: DoctorDisk, Status: DoctorWarn,
			Message: "Only " + msg, Fix: "Free some space: restic's cache and bwf's state live there"}
	}
	return DoctorCheck{ID: DoctorDisk, Status: DoctorOK, Message: msg}
}

// DoctorMissingText is "Missing: A, B, C and N more" (at most three
// paths).
func DoctorMissingText(missing []string) string {
	if len(missing) <= 3 {
		return "Missing: " + strings.Join(missing, ", ")
	}
	return fmt.Sprintf("Missing: %s and %d more", strings.Join(missing[:3], ", "), len(missing)-3)
}
