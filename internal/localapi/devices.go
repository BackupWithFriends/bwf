package localapi

// Devices (laptops), contracts §24.11.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Enrolment states (box role).
const (
	EnrolWaiting       = "waiting"        // slot a posted, no reply yet
	EnrolConfirmNeeded = "confirm_needed" // earlier builds only: a device answered, waiting for the words
	EnrolDone          = "done"
	EnrolExpired       = "expired"
	EnrolCancelled     = "cancelled"
	EnrolDeclined      = "declined"
	EnrolFailed        = "failed"
)

// A device code's life (contracts §29): DeviceAddRequest.ExpiresSeconds
// is from MinCodeLife to MaxCodeLife; MaxCodeLife is also the default.
// MaxCodeLife is the rendezvous mailbox's own life (rendezvous.MailboxTTL,
// never extended): a code cannot outlive its mailbox.
const (
	MinCodeLife = 10 * time.Minute
	MaxCodeLife = 24 * time.Hour
)

// CheckCodeLife says why d is not a device code's life (nil if it is).
func CheckCodeLife(d time.Duration) error {
	if d < MinCodeLife || d > MaxCodeLife {
		return errors.New("a connection code lasts from 10 minutes to 24 hours")
	}
	return nil
}

// Device link states (device role).
const (
	LinkConfirmNeeded = "confirm_needed"
	LinkWaitingBox    = "waiting_box"
	LinkActive        = "active"
	LinkRevoked       = "revoked"
	LinkNone          = "none"
)

// Device connection states.
const (
	DeviceConnected      = "connected"
	DeviceOffline        = "offline"
	DeviceNeverConnected = "never_connected"
	BoxConnected         = "connected"
	BoxConnecting        = "connecting"
	BoxDisconnected      = "disconnected"
)

// Device run states (device role).
const (
	DeviceRunIdle        = "idle"
	DeviceRunWaiting     = "waiting"
	DeviceRunRunning     = "running"
	DeviceRunPaused      = "paused"
	DeviceRunUnavailable = "unavailable"
)

// DeviceAddRequest is the body of POST /v1/devices. Without AllFriends,
// Destinations and HomeOnly a new set is home only (contracts §25.3).
type DeviceAddRequest struct {
	Name         string    `json:"name"`
	Set          string    `json:"set,omitempty"`          // reattach: a device set ref
	AllFriends   *bool     `json:"all_friends,omitempty"`  // every friend, present and future
	Destinations *[]string `json:"destinations,omitempty"` // partner refs
	HomeOnly     bool      `json:"home_only,omitempty"`
	// QuotaBytes is the new device's storage limit (0 = none); absent:
	// the box's default for new devices (contracts §25.2).
	QuotaBytes *uint64 `json:"quota_bytes,omitempty"`
	// ExpiresSeconds is the code's life in seconds, from MinCodeLife to
	// MaxCodeLife; absent: MaxCodeLife (contracts §29). Sent only when
	// chosen, so that an older box still takes the request.
	ExpiresSeconds int64 `json:"expires_seconds,omitempty"`
}

// Enrolment is a pending or finished enrolment on the box.
type Enrolment struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	SetID     string    `json:"set_id,omitempty"` // reattach only
	State     string    `json:"state"`
	Code      string    `json:"code,omitempty"` // POST /v1/devices only; display form (§24.3.2)
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
	// A candidate (confirm_needed):
	PublicKey  string    `json:"public_key,omitempty"`
	Words      string    `json:"words,omitempty"`
	OS         string    `json:"os,omitempty"`
	Arch       string    `json:"arch,omitempty"`
	Software   string    `json:"software,omitempty"`
	ReceivedAt time.Time `json:"received_at,omitzero"`
	Error      string    `json:"error,omitempty"`     // failed
	DeviceID   string    `json:"device_id,omitempty"` // done
	// Where a new set goes (contracts §25.3; not for a reattach, whose
	// set keeps its destinations): every friend, the named friends, or
	// home only. QuotaBytes is the new device's storage limit (§25.2).
	AllFriends   bool     `json:"all_friends,omitempty"`
	Destinations []string `json:"destinations,omitempty"`
	HomeOnly     bool     `json:"home_only,omitempty"`
	QuotaBytes   uint64   `json:"quota_bytes"`
}

// Device is an enrolled device as the box sees it.
type Device struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
	// Words are the six verification words of this box's and the device's
	// keys, for information: the device shows the same (contracts §29).
	Words string `json:"words,omitempty"`
	// JoinNotice is "X (os/arch) connected on DATE. Not yours? …" (the
	// owner's wording), shown for 7 days after the device joined until
	// the owner dismisses it (contracts §29); "" otherwise.
	JoinNotice string `json:"join_notice,omitempty"`
	// ConfirmNeeded: the device continues an earlier set and waits for
	// the owner's confirmation until ConfirmBy (contracts §29.12); it gets
	// nothing from the set until then. ContinuesSet is the set's label.
	ConfirmNeeded         bool        `json:"confirm_needed,omitempty"`
	ConfirmBy             time.Time   `json:"confirm_by,omitzero"`
	ContinuesSet          string      `json:"continues_set,omitempty"`
	TunnelAddress         string      `json:"tunnel_address"`
	SetID                 string      `json:"set_id"`
	OS                    string      `json:"os"`
	Arch                  string      `json:"arch"`
	Software              string      `json:"software"`
	EnrolledAt            time.Time   `json:"enrolled_at"`
	Connection            string      `json:"connection"` // "connected" | "offline" | "never_connected"
	Endpoint              string      `json:"endpoint,omitempty"`
	LastSeenAt            time.Time   `json:"last_seen_at,omitzero"`
	LastBackupAt          time.Time   `json:"last_backup_at,omitzero"` // run.last_success_at of its set
	LastSnapshotArrivedAt time.Time   `json:"last_snapshot_arrived_at,omitzero"`
	LastError             string      `json:"last_error,omitempty"`
	Running               bool        `json:"running"` // a backup session is active
	SizeBytes             uint64      `json:"size_bytes"`
	QuotaBytes            uint64      `json:"quota_bytes"`
	BackupOldDays         int         `json:"backup_old_days"`          // as stored: 0 box setting, -1 off
	BackupOldDaysInForce  int         `json:"backup_old_days_in_force"` // 0 = off
	Runs                  []DeviceRun `json:"runs"`                     // ≤ 10, newest first; never null
	Warnings              []Warning   `json:"warnings"`                 // §24.15; never null
	// Where its set's backups are copied (contracts §25.3): every friend
	// (AllFriends), the named friends (Destinations, never null), or no
	// friend at all (HomeOnly).
	AllFriends   bool     `json:"all_friends"`
	Destinations []string `json:"destinations"`
	HomeOnly     bool     `json:"home_only"`
}

// Copies says in words where a device's set (or a pending enrolment's new
// set) is copied: "every friend", the friends' names, or "home only".
func Copies(allFriends, homeOnly bool, names []string) string {
	switch {
	case allFriends:
		return "every friend"
	case homeOnly || len(names) == 0:
		return "home only"
	}
	out := names[0]
	for _, n := range names[1:] {
		out += ", " + n
	}
	return out
}

// DeviceRun is one session of a device as the box recorded it (and one
// run of the device's own history).
type DeviceRun struct {
	ID           string    `json:"id,omitempty"` // device history only
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at,omitzero"`
	Kind         string    `json:"kind"`   // box: "backup" | "read"; device history: "scheduled" | "catch_up" | "now" | "retry"
	Result       string    `json:"result"` // "ok" | "warning" | "failed" | "cancelled" (an expired session is "failed")
	Snapshot     string    `json:"snapshot,omitempty"`
	FilesNew     int64     `json:"files_new"`
	FilesChanged int64     `json:"files_changed"`
	BytesAdded   int64     `json:"bytes_added"`
	Error        string    `json:"error,omitempty"`
	Warning      string    `json:"warning,omitempty"`
}

// DeviceUpdate is the body of PUT /v1/devices/{ref} (absent = unchanged).
type DeviceUpdate struct {
	Name          *string `json:"name,omitempty"`
	BackupOldDays *int    `json:"backup_old_days,omitempty"` // -1, 0, 1..365
	QuotaBytes    *uint64 `json:"quota_bytes,omitempty"`
	// DismissJoinNotice hides "X joined this server" (contracts §29).
	DismissJoinNotice bool `json:"dismiss_join_notice,omitempty"`
}

// JoinNoticeText is a device's join notice (contracts §29). on is the
// date in the box's time zone.
func JoinNoticeText(name, os, arch, on string) string {
	return fmt.Sprintf("%s (%s/%s) connected on %s. Not yours? Remove it: bwf client revoke %q", name, os, arch, on, name)
}

// ConfirmNoticeText is the join notice of a device that waits for the
// owner's confirmation (contracts §29.12). on and by are dates in the
// box's time zone.
func ConfirmNoticeText(name, os, arch, on, set, words, by string) string {
	return fmt.Sprintf("%s (%s/%s) connected on %s to continue the set %s; its six words are %s. It waits for your confirmation and gets nothing from that set until then: bwf client confirm %q if it is yours, else bwf client revoke %q. Unconfirmed, it is removed on %s",
		name, os, arch, on, set, words, name, name, by)
}

// ConfirmDeviceRequest is the body of POST /v1/devices/{ref}/confirm
// (contracts §29.12).
type ConfirmDeviceRequest struct {
	WordsMatch bool `json:"words_match"`
}

// DeviceList is the answer of GET /v1/devices.
type DeviceList struct {
	Devices           []Device    `json:"devices"`
	PendingEnrolments []Enrolment `json:"pending_enrolments"`
}

// RevokeRequest is the body of POST /v1/devices/{ref}/revoke.
type RevokeRequest struct {
	ConfirmName string `json:"confirm_name"`
}

// RevokeResult is the answer of POST /v1/devices/{ref}/revoke.
type RevokeResult struct {
	Device Device `json:"device"` // as it was
	Set    Set    `json:"set"`    // the kept set
}

// EnrolRequest is the body of POST /v1/enrol. The code is a secret.
type EnrolRequest struct {
	Code string `json:"code"`
	// ReplacePending first ends an enrolment in progress (confirm_needed
	// or waiting_box), as cancel does, then enrols with the new code
	// (contracts §28.1.3). It changes nothing for an active link.
	ReplacePending bool `json:"replace_pending,omitempty"`
}

// DeviceEnrolment is the device's link as the device sees it.
type DeviceEnrolment struct {
	State        string    `json:"state"` // the link states, or "none"
	BoxName      string    `json:"box_name,omitempty"`
	BoxPublicKey string    `json:"box_public_key,omitempty"`
	DeviceName   string    `json:"device_name,omitempty"`
	Words        string    `json:"words,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	Rendezvous   string    `json:"rendezvous,omitempty"`
	// CreatedAt is when the link was made: the enrolment's start (contracts
	// §28.1.3).
	CreatedAt time.Time `json:"created_at,omitzero"`
	// AwaitingConfirm: the link is active but the box's owner has not
	// confirmed this device yet (contracts §29.12), as the box last said.
	AwaitingConfirm bool `json:"awaiting_confirm,omitempty"`
}

// DeviceSelf is the device's own view (GET /v1/device).
type DeviceSelf struct {
	Link     DeviceEnrolment `json:"link"`
	SetID    string          `json:"set_id,omitempty"`
	Box      DeviceBox       `json:"box"`
	Sources  []string        `json:"sources"`  // never null
	Excludes []string        `json:"excludes"` // never null
	Schedule SetSchedule     `json:"schedule"`
	Paused   bool            `json:"paused"`
	Run      DeviceRunInfo   `json:"run"`
	BoxView  *DeviceBoxView  `json:"box_view,omitempty"` // the last GET /v1/device/status, with its time
	Restic   ResticStatus    `json:"restic"`
	Warnings []Warning       `json:"warnings"` // §24.15; never null
}

// DeviceBox describes the device's box.
type DeviceBox struct {
	Name          string    `json:"name"`
	PublicKey     string    `json:"public_key"`
	TunnelAddress string    `json:"tunnel_address"`
	Connection    string    `json:"connection"` // "connected" | "connecting" | "disconnected"
	Endpoint      string    `json:"endpoint,omitempty"`
	LastSeenAt    time.Time `json:"last_seen_at,omitzero"`
	LastError     string    `json:"last_error,omitempty"` // §13.4's explanation, naming the box
	Software      string    `json:"software,omitempty"`
}

// DeviceRunInfo is the device's run state.
type DeviceRunInfo struct {
	State          string    `json:"state"` // "idle" | "waiting" | "running" | "paused" | "unavailable"
	Operation      string    `json:"operation,omitempty"`
	NextRunAt      time.Time `json:"next_run_at,omitzero"`
	LastRunAt      time.Time `json:"last_run_at,omitzero"`
	LastSuccessAt  time.Time `json:"last_success_at,omitzero"`
	LastError      string    `json:"last_error,omitempty"`
	Warning        string    `json:"warning,omitempty"`
	MissingSources []string  `json:"missing_sources,omitempty"`
	// Progress is the backup's progress while State is "running" and
	// restic has reported (contracts §28.5).
	Progress *RunProgress `json:"progress,omitempty"`
	// WaitingSince is since when State is "waiting" (memory only: it
	// starts again when bwfd restarts).
	WaitingSince time.Time `json:"waiting_since,omitzero"`
}

// DeviceBoxView is the box's last answer to GET /v1/device/status.
type DeviceBoxView struct {
	FetchedAt             time.Time    `json:"fetched_at"`
	SetID                 string       `json:"set_id"`
	Snapshots             int          `json:"snapshots"`
	SizeBytes             uint64       `json:"size_bytes"`
	LastSnapshotArrivedAt time.Time    `json:"last_snapshot_arrived_at,omitzero"`
	LastPruneAt           time.Time    `json:"last_prune_at,omitzero"`
	Copies                []DeviceCopy `json:"copies"`
	Warnings              []string     `json:"warnings"`
	// QuotaBytes is this device's storage limit on the box (0 = none),
	// UsedBytes what its backups take there, and StoreFull "quota" or
	// "cap" when the box refused an upload for lack of space within 24
	// hours (contracts §25.2).
	QuotaBytes uint64 `json:"quota_bytes,omitempty"`
	UsedBytes  uint64 `json:"used_bytes,omitempty"`
	StoreFull  string `json:"store_full,omitempty"`
}

// DeviceCopy is one of the device set's copies on a friend.
type DeviceCopy struct {
	Friend                   string    `json:"friend"`
	State                    string    `json:"state"`
	NewestSnapshotMirroredAt time.Time `json:"newest_snapshot_mirrored_at,omitzero"`
	LastCompleteAt           time.Time `json:"last_complete_at,omitzero"`
}

// DeviceSettingsRequest is the body of PUT /v1/device (absent =
// unchanged).
type DeviceSettingsRequest struct {
	Sources  *[]string           `json:"sources,omitempty"`
	Excludes *[]string           `json:"excludes,omitempty"`
	Schedule *SetScheduleRequest `json:"schedule,omitempty"`
	Paused   *bool               `json:"paused,omitempty"`
}

// DeviceHistory is the answer of GET /v1/device/history.
type DeviceHistory struct {
	Runs []DeviceRun `json:"runs"`
}

// LsEntry is one entry of a snapshot directory.
type LsEntry struct {
	Name  string    `json:"name"`
	Type  string    `json:"type"`
	Size  uint64    `json:"size"`
	MTime time.Time `json:"mtime"`
}

// LsResult is the answer of GET /v1/device/snapshots/{id}/ls.
type LsResult struct {
	Path      string    `json:"path"`
	Entries   []LsEntry `json:"entries"`
	Truncated bool      `json:"truncated"`
}

// DeviceRestoreRequest is the body of POST /v1/device/restore.
type DeviceRestoreRequest struct {
	Snapshot string   `json:"snapshot"`
	Target   string   `json:"target"`
	Include  []string `json:"include,omitempty"`
	Force    bool     `json:"force,omitempty"` // see RestoreRequest.Force
	// Destinations and Plan: see RestoreRequest.
	Destinations map[string]string `json:"destinations,omitempty"`
	Plan         bool              `json:"plan,omitempty"`
}

// ---- Client, box role

// Devices calls GET /v1/devices.
func (c *Client) Devices(ctx context.Context) (DeviceList, error) {
	var out DeviceList
	err := c.do(ctx, http.MethodGet, "/v1/devices", nil, &out)
	return out, err
}

// AddDevice calls POST /v1/devices. The answer's Code is a secret: show
// it, never log it.
func (c *Client) AddDevice(ctx context.Context, req DeviceAddRequest) (Enrolment, error) {
	var out Enrolment
	err := c.do(ctx, http.MethodPost, "/v1/devices", req, &out)
	return out, err
}

// Enrolment calls GET /v1/devices/enrolments/{id}.
func (c *Client) Enrolment(ctx context.Context, id string) (Enrolment, error) {
	var out Enrolment
	err := c.do(ctx, http.MethodGet, "/v1/devices/enrolments/"+url.PathEscape(id), nil, &out)
	return out, err
}

// CancelEnrolment calls DELETE /v1/devices/enrolments/{id}.
func (c *Client) CancelEnrolment(ctx context.Context, id string) (Enrolment, error) {
	var out Enrolment
	err := c.do(ctx, http.MethodDelete, "/v1/devices/enrolments/"+url.PathEscape(id), nil, &out)
	return out, err
}

// Device calls GET /v1/devices/{ref}.
func (c *Client) Device(ctx context.Context, ref string) (Device, error) {
	var out Device
	err := c.do(ctx, http.MethodGet, "/v1/devices/"+url.PathEscape(ref), nil, &out)
	return out, err
}

// UpdateDevice calls PUT /v1/devices/{ref}.
func (c *Client) UpdateDevice(ctx context.Context, ref string, req DeviceUpdate) (Device, error) {
	var out Device
	err := c.do(ctx, http.MethodPut, "/v1/devices/"+url.PathEscape(ref), req, &out)
	return out, err
}

// RevokeDevice calls POST /v1/devices/{ref}/revoke.
func (c *Client) RevokeDevice(ctx context.Context, ref, confirmName string) (RevokeResult, error) {
	var out RevokeResult
	err := c.do(ctx, http.MethodPost, "/v1/devices/"+url.PathEscape(ref)+"/revoke", RevokeRequest{ConfirmName: confirmName}, &out)
	return out, err
}

// ConfirmDevice calls POST /v1/devices/{ref}/confirm (contracts §29.12).
func (c *Client) ConfirmDevice(ctx context.Context, ref string) (Device, error) {
	var out Device
	err := c.do(ctx, http.MethodPost, "/v1/devices/"+url.PathEscape(ref)+"/confirm", ConfirmDeviceRequest{WordsMatch: true}, &out)
	return out, err
}

// ---- Client, device role

// Enrol calls POST /v1/enrol. code is a secret.
func (c *Client) Enrol(ctx context.Context, code string) (DeviceEnrolment, error) {
	return c.EnrolWith(ctx, EnrolRequest{Code: code})
}

// EnrolWith calls POST /v1/enrol with a whole request.
func (c *Client) EnrolWith(ctx context.Context, req EnrolRequest) (DeviceEnrolment, error) {
	var out DeviceEnrolment
	err := c.do(ctx, http.MethodPost, "/v1/enrol", req, &out)
	return out, err
}

// EnrolStatus calls GET /v1/enrol.
func (c *Client) EnrolStatus(ctx context.Context) (DeviceEnrolment, error) {
	var out DeviceEnrolment
	err := c.do(ctx, http.MethodGet, "/v1/enrol", nil, &out)
	return out, err
}

// EnrolCancel calls POST /v1/enrol/cancel.
func (c *Client) EnrolCancel(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/enrol/cancel", struct{}{}, nil)
}

// EnrolForget calls POST /v1/enrol/forget.
func (c *Client) EnrolForget(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/enrol/forget", struct{}{}, nil)
}

// DeviceSelf calls GET /v1/device.
func (c *Client) DeviceSelf(ctx context.Context) (DeviceSelf, error) {
	var out DeviceSelf
	err := c.do(ctx, http.MethodGet, "/v1/device", nil, &out)
	return out, err
}

// UpdateDeviceSettings calls PUT /v1/device.
func (c *Client) UpdateDeviceSettings(ctx context.Context, req DeviceSettingsRequest) (DeviceSelf, error) {
	var out DeviceSelf
	err := c.do(ctx, http.MethodPut, "/v1/device", req, &out)
	return out, err
}

// DeviceRunNow calls POST /v1/device/run. The run's state is "running"
// when it started (200) and "waiting" when the box is not connected
// (202).
func (c *Client) DeviceRunNow(ctx context.Context) (DeviceRunInfo, error) {
	var out DeviceRunInfo
	err := c.do(ctx, http.MethodPost, "/v1/device/run", struct{}{}, &out)
	return out, err
}

// FolderSuggestion is the answer of GET /v1/device/suggestions (contracts
// §28.3.2): what this computer's user would usually back up. It is never
// stored.
type FolderSuggestion struct {
	Sources  []string `json:"sources"`  // never null
	Excludes []string `json:"excludes"` // never null
}

// DeviceSuggestions calls GET /v1/device/suggestions.
func (c *Client) DeviceSuggestions(ctx context.Context) (FolderSuggestion, error) {
	var out FolderSuggestion
	err := c.do(ctx, http.MethodGet, "/v1/device/suggestions", nil, &out)
	return out, err
}

// DeviceHistory calls GET /v1/device/history.
func (c *Client) DeviceHistory(ctx context.Context) (DeviceHistory, error) {
	var out DeviceHistory
	err := c.do(ctx, http.MethodGet, "/v1/device/history", nil, &out)
	return out, err
}

// DeviceSnapshots calls GET /v1/device/snapshots.
func (c *Client) DeviceSnapshots(ctx context.Context) (SnapshotList, error) {
	var out SnapshotList
	err := c.do(ctx, http.MethodGet, "/v1/device/snapshots", nil, &out)
	return out, err
}

// DeviceLs calls GET /v1/device/snapshots/{id}/ls?path=.
func (c *Client) DeviceLs(ctx context.Context, snapshot, path string) (LsResult, error) {
	var out LsResult
	err := c.do(ctx, http.MethodGet, "/v1/device/snapshots/"+url.PathEscape(snapshot)+"/ls?path="+url.QueryEscape(path), nil, &out)
	return out, err
}

// DeviceRestore calls POST /v1/device/restore.
func (c *Client) DeviceRestore(ctx context.Context, req DeviceRestoreRequest) (RestoreJob, error) {
	var out RestoreJob
	err := c.do(ctx, http.MethodPost, "/v1/device/restore", req, &out)
	return out, err
}

// IsWrongRole reports whether err is a 409 wrong_role answer.
func IsWrongRole(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == CodeWrongRole
}
