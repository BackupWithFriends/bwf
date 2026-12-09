// Package alert holds bwf's alerting pieces (plan §10, contracts §18.5):
// edge detection for alert conditions, the notification sent for each edge,
// and the two ways of delivering it, a webhook (JSON POST) and email
// (SMTP).
//
// It decides nothing about when a condition holds; the daemon evaluates
// the conditions, keeps the alert state in state.json and runs the
// delivery queue. This package imports no other bwf package.
//
// Secrets: the webhook URL (which usually carries an access token in its
// path) and the SMTP password are never put into an error, a log line or a
// notification. Errors name the webhook only as RedactURL shows it.
package alert

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Condition names (contracts §18.5). Each is evaluated per pairing; the
// repository conditions also per repository.
const (
	Unreachable             = "unreachable"
	SnapshotOld             = "snapshot_old"
	QuotaMyData             = "quota_my_data"
	QuotaTheirData          = "quota_their_data"
	NotInitializedMyData    = "not_initialized_my_data"
	NotInitializedTheirData = "not_initialized_their_data"

	// M5b slice 2 (contracts §19.9 to §19.11).

	// BackupOld: a backup set's last successful local backup is older
	// than snapshot_max_age_s. Per set; no partner.
	BackupOld = "backup_old"
	// LocalCorrupt: a mirror round found files in a set's local
	// repository whose content does not match their name. Per set; no
	// partner.
	LocalCorrupt = "local_corrupt"
	// ScrubCorruptTheirData: this box's scrub found damaged files in a
	// partner's repository here; ScrubCorruptMyData: the partner's scrub
	// found damaged files in ours (from its status report).
	ScrubCorruptTheirData = "scrub_corrupt_their_data"
	ScrubCorruptMyData    = "scrub_corrupt_my_data"
	// SourceMissing: a source of a backup set did not exist at its last
	// backup (an unmounted disk, a renamed folder); restic skipped it.
	// Per set; no partner.
	SourceMissing = "source_missing"
	// CheckFailed: restic check (or its read check) of a set's local
	// repository found a problem. Per set; no partner.
	CheckFailed = "check_failed"
	// DeviceBackupOld: a device set's newest consistent snapshot arrived
	// longer ago than the device's period (contracts §24.15). Per set; no
	// partner.
	DeviceBackupOld = "device_backup_old"

	// M5b slice 3 (contracts §21.7).

	// HoldBurstTheirData: more than hold_burst_percent of a partner's
	// repository here (or its whole area, repository "") moved into the
	// hold within the burst window; HoldBurstMyData: the same of ours on
	// the partner's box, from its report.
	HoldBurstTheirData = "hold_burst_their_data"
	HoldBurstMyData    = "hold_burst_my_data"
	// HoldShortening: the partner asked to shorten the delete hold of its
	// data here; the change is pending. Pairing-wide.
	HoldShortening = "hold_shortening"

	// The lifecycle (contracts §22.9), pairing-wide; no threshold turns
	// them off. Unpaired: the pairing has ended (both boxes). Grace
	// ending: the storer deletes the partner's data within 7 days (their
	// data here, or, as the partner's report says, our data there).
	// ReplaceWaiting: a new box waits for the friend's confirmation.
	// RecoveryIdentityConflict: the friend holds another recovery
	// identity for this household.
	Unpaired                 = "unpaired"
	GraceEndingTheirData     = "grace_ending_their_data"
	GraceEndingMyData        = "grace_ending_my_data"
	ReplaceWaiting           = "replace_waiting"
	RecoveryIdentityConflict = "recovery_identity_conflict"

	// RemovedMyData is the condition name of a notice (contracts
	// §23.12): the partner's owner removed this box's data on the
	// partner's box. It has no on/off state; nothing clears it.
	RemovedMyData = "removed_my_data"
)

// Notification states and events.
const (
	Started = "started"
	Cleared = "cleared"

	EventAlert = "alert"
	EventTest  = "test"
	// EventNotice and Notice: a one-off notification (contracts §23.12),
	// sent exactly once, with event and state "notice".
	EventNotice = "notice"
	Notice      = "notice"
)

// Key identifies one alert condition of one pairing: the condition and,
// for repository conditions, the repository id ("" otherwise).
type Key struct {
	Condition  string
	Repository string
}

func (k Key) String() string {
	if k.Repository == "" {
		return k.Condition
	}
	return k.Condition + "/" + k.Repository
}

// Reading is what an evaluation found for one condition.
type Reading int

const (
	// Unknown: the evaluation could not tell (no report from the partner
	// yet, the repository is not being served, the first connectivity
	// check is still running). An unknown reading changes nothing, so a
	// restart or a partner that cannot be asked never clears or restarts
	// an alert.
	Unknown Reading = iota
	Off
	On
)

// Observation is one condition's reading, with the sentence to send if it
// turns on.
type Observation struct {
	Key     Key
	Reading Reading
	Message string
}

// Active is a condition that is on.
type Active struct {
	Key     Key
	Since   time.Time
	Message string
}

// Edge is a condition turning on (Started) or off (Cleared).
type Edge struct {
	Key     Key
	State   string    // Started or Cleared
	Since   time.Time // when the condition started
	Time    time.Time // when this edge happened
	Message string
}

// Diff applies observations to the set of active conditions and returns
// the new set and the edges, in the order of the observations:
//
//   - On for a condition that is not active: it starts (an edge, Since =
//     now).
//   - Off for an active condition: it clears (an edge).
//   - Unknown, or no observation at all: no change.
//   - On for an active condition: no change (the first message and time
//     are kept, so a slowly changing number does not cause writes).
//
// active is not modified.
func Diff(active []Active, obs []Observation, now time.Time) (next []Active, edges []Edge) {
	next = slices.Clone(active)
	find := func(k Key) int {
		return slices.IndexFunc(next, func(a Active) bool { return a.Key == k })
	}
	for _, o := range obs {
		i := find(o.Key)
		switch {
		case o.Reading == On && i < 0:
			next = append(next, Active{Key: o.Key, Since: now, Message: o.Message})
			edges = append(edges, Edge{Key: o.Key, State: Started, Since: now, Time: now, Message: o.Message})
		case o.Reading == Off && i >= 0:
			a := next[i]
			next = slices.Delete(next, i, i+1)
			edges = append(edges, Edge{Key: o.Key, State: Cleared, Since: a.Since, Time: now, Message: clearedMessage(a.Message)})
		}
	}
	return next, edges
}

// clearedMessage turns a condition's message into the "cleared" one.
func clearedMessage(started string) string {
	return "Resolved: " + started
}

// Notification is what is sent for one edge, as the webhook's JSON body
// and as the content of an email (contracts §18.5).
type Notification struct {
	Schema     int       `json:"schema"` // 1
	Event      string    `json:"event"`  // EventAlert, EventNotice or EventTest
	ID         string    `json:"id"`     // the same on every attempt
	Box        string    `json:"box"`    // this box's display name
	Partner    string    `json:"partner"`
	PartnerID  string    `json:"partner_id"`
	Condition  string    `json:"condition"`
	Repository string    `json:"repository"`
	State      string    `json:"state"` // Started, Cleared, Notice, or "test"
	Since      time.Time `json:"since,omitzero"`
	Time       time.Time `json:"time"`
	Message    string    `json:"message"`
	// Text repeats the message with the box name, for chat services that
	// show a "text" field (Slack, Mattermost and similar).
	Text string `json:"text"`
}

// NewTest returns the notification "bwf settings --test-alert" sends.
func NewTest(id, box string, now time.Time) Notification {
	msg := "This is a test alert from bwf. If you can read it, alerts reach you."
	return Notification{
		Schema: 1, Event: EventTest, ID: id, Box: box,
		Condition: EventTest, State: EventTest, Time: now.UTC(), Message: msg,
		Text: textFor(box, msg),
	}
}

// Fill sets the fields derived from the others (Schema, Event, Text) and
// normalises times to UTC.
func (n *Notification) Fill() {
	n.Schema = 1
	if n.Event == "" {
		n.Event = EventAlert
		if n.State == Notice {
			n.Event = EventNotice
		}
	}
	n.Since, n.Time = n.Since.UTC(), n.Time.UTC()
	n.Text = textFor(n.Box, n.Message)
}

func textFor(box, msg string) string {
	if box == "" {
		return msg
	}
	return "bwf on " + box + ": " + msg
}

// Subject is the email subject line: "[bwf] <box>: <partner> <condition>
// started". Control characters are removed (the names are validated
// elsewhere; this keeps the header one line whatever they hold).
func (n Notification) Subject() string {
	var s string
	if n.Event == EventTest {
		s = fmt.Sprintf("[bwf] %s: test alert", n.Box)
	} else {
		what := n.Condition
		if n.Repository != "" {
			what += " (" + n.Repository + ")"
		}
		s = fmt.Sprintf("[bwf] %s: %s %s %s", n.Box, n.Partner, what, n.State)
	}
	return stripControl(s)
}

// Body is the plain-text email body: the message, then the fields.
func (n Notification) Body() string {
	var b strings.Builder
	b.WriteString(n.Message)
	b.WriteString("\n\n")
	field := func(name, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-11s %s\n", name+":", v)
		}
	}
	field("Server", n.Box)
	field("Friend", n.Partner)
	field("Friend ID", n.PartnerID)
	field("Condition", n.Condition)
	field("Repository", n.Repository)
	field("State", n.State)
	if !n.Since.IsZero() {
		field("Since", n.Since.UTC().Format(time.RFC3339))
	}
	field("Time", n.Time.UTC().Format(time.RFC3339))
	field("Alert ID", n.ID)
	b.WriteString("\nSent by bwf (Backup With Friends).\n")
	return b.String()
}

// stripControl removes ASCII control characters (CR and LF in particular).
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
