package localapi

// Devices (laptops), contracts §24.11.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

// Enrolment states (box role).
const (
	EnrolWaiting       = "waiting"        // slot a posted, no reply yet
	EnrolConfirmNeeded = "confirm_needed" // a device answered: compare the words
	EnrolDone          = "done"
	EnrolExpired       = "expired"
	EnrolCancelled     = "cancelled"
	EnrolDeclined      = "declined"
	EnrolFailed        = "failed"
)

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

// DeviceAddRequest is the body of POST /v1/devices.
type DeviceAddRequest struct {
	Name         string    `json:"name"`
	Set          string    `json:"set,omitempty"`          // reattach: a device set ref
	AllFriends   *bool     `json:"all_friends,omitempty"`  // default true (§24.3.5 step 4)
	Destinations *[]string `json:"destinations,omitempty"` // partner refs
	HomeOnly     bool      `json:"home_only,omitempty"`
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
}

// Device is an enrolled device as the box sees it.
type Device struct {
	ID                    string      `json:"id"`
	Name                  string      `json:"name"`
	PublicKey             string      `json:"public_key"`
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

// ConfirmEnrolmentRequest is the body of POST
// /v1/devices/enrolments/{id}/confirm.
type ConfirmEnrolmentRequest struct {
	PublicKey  string `json:"public_key"`
	WordsMatch bool   `json:"words_match"`
}

// EnrolRequest is the body of POST /v1/enrol. The code is a secret.
type EnrolRequest struct {
	Code string `json:"code"`
}

// EnrolConfirmRequest is the body of POST /v1/enrol/confirm.
type EnrolConfirmRequest struct {
	BoxPublicKey string `json:"box_public_key"`
	WordsMatch   bool   `json:"words_match"`
}

// DeviceEnrolment is the device's link as the device sees it.
type DeviceEnrolment struct {
	State        string    `json:"state"` // the link states, or "none"
	BoxName      string    `json:"box_name,omitempty"`
	BoxPublicKey string    `json:"box_public_key,omitempty"`
	DeviceName   string    `json:"device_name,omitempty"`
	Words        string    `json:"words,omitempty"` // confirm_needed only
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	Rendezvous   string    `json:"rendezvous,omitempty"`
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

// ConfirmEnrolment calls POST /v1/devices/enrolments/{id}/confirm.
func (c *Client) ConfirmEnrolment(ctx context.Context, id, publicKey string) (Device, error) {
	var out Device
	err := c.do(ctx, http.MethodPost, "/v1/devices/enrolments/"+url.PathEscape(id)+"/confirm",
		ConfirmEnrolmentRequest{PublicKey: publicKey, WordsMatch: true}, &out)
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

// ---- Client, device role

// Enrol calls POST /v1/enrol. code is a secret.
func (c *Client) Enrol(ctx context.Context, code string) (DeviceEnrolment, error) {
	var out DeviceEnrolment
	err := c.do(ctx, http.MethodPost, "/v1/enrol", EnrolRequest{Code: code}, &out)
	return out, err
}

// EnrolStatus calls GET /v1/enrol.
func (c *Client) EnrolStatus(ctx context.Context) (DeviceEnrolment, error) {
	var out DeviceEnrolment
	err := c.do(ctx, http.MethodGet, "/v1/enrol", nil, &out)
	return out, err
}

// EnrolConfirm calls POST /v1/enrol/confirm.
func (c *Client) EnrolConfirm(ctx context.Context, boxPublicKey string) (DeviceEnrolment, error) {
	var out DeviceEnrolment
	err := c.do(ctx, http.MethodPost, "/v1/enrol/confirm", EnrolConfirmRequest{BoxPublicKey: boxPublicKey, WordsMatch: true}, &out)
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
