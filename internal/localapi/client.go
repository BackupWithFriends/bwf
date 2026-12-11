package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"syscall"
)

// maxResponse bounds how much of a daemon answer is read. The daemon is
// this computer's own bwfd on an owner-only socket, so the bound only
// guards memory against a broken answer. It must hold the largest answer
// the state's limits allow in practice: GET /v1/status and /v1/sets on a
// box at the device ceiling (64 box sets plus state.MaxDeviceSets = 1024
// device sets, contracts §25.4, each with up to 8 warnings and a 2000-byte
// error) and GET /v1/devices (10 runs per device) take several MB. 1 MiB
// was enough for slice 1's 32 devices but not for this ceiling.
const maxResponse = 64 << 20

// APIError is an error answer from bwfd.
type APIError struct {
	Status  int    // HTTP status
	Code    string // for example "pairing_failed"
	Message string // human text from the daemon
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("bwfd answered HTTP %d (%s)", e.Status, e.Code)
}

// NotRunningError means nothing is listening on the socket.
type NotRunningError struct{ SocketPath string }

func (e *NotRunningError) Error() string {
	if e.SocketPath != "" && e.SocketPath == SystemSocket() && SystemInstalled() {
		return notRunningSystem(runtime.GOOS, e.SocketPath)
	}
	return "bwfd is not running (no socket at " + e.SocketPath + ")"
}

// notRunningSystem is the message for a system install's stopped service
// (Windows, macOS): what to do, not only the missing socket.
func notRunningSystem(goos, socket string) string {
	msg := "the bwf service (bwfd) is stopped (no socket at " + socket + ")"
	switch goos {
	case "windows":
		msg += `. Start it with "Start bwf" in the tray, or as an administrator: sc start bwfd`
	case "darwin":
		msg += `. Start it with "Start bwf" in the menu bar, or: sudo launchctl kickstart system/com.backupwithfriends.bwfd`
	}
	return msg
}

// PermissionError means the caller's account may not open the socket
// (EACCES): on a box installed from a package, it is not in the group
// bwf (contracts §27.4.3).
type PermissionError struct{ SocketPath string }

// Error names the literal word USER, never the account's name.
func (e *PermissionError) Error() string {
	return "permission denied on " + e.SocketPath + ": your account may not use this bwfd. " +
		"On a server installed from a package, ask its administrator to add you to the group bwf " +
		"(sudo usermod -aG bwf USER), then log in again."
}

// Client talks to bwfd over its unix socket.
type Client struct {
	socket string
	hc     *http.Client
}

// NewClient returns a client for the daemon listening on socketPath.
func NewClient(socketPath string) *Client {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{socket: socketPath, hc: &http.Client{Transport: tr}}
}

// do sends one request and decodes a 2xx JSON answer into out (if non-nil).
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	// The host is ignored by the daemon; the socket is the address.
	req, err := http.NewRequestWithContext(ctx, method, "http://bwfd"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if isNotRunning(err) || dialFailedWithoutSocket(err, c.socket) {
			return &NotRunningError{SocketPath: c.socket}
		}
		if errors.Is(err, fs.ErrPermission) {
			return &PermissionError{SocketPath: c.socket}
		}
		// Strip the made-up URL; keep the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("talking to bwfd: %w", err)
	}
	defer resp.Body.Close()
	// One byte more than the bound tells a too-large answer from one that
	// fits exactly, so it is reported as such, not as malformed JSON.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return fmt.Errorf("reading bwfd answer: %w", err)
	}
	if len(raw) > maxResponse {
		return fmt.Errorf("bwfd's answer is larger than %d MiB, more than this program reads", maxResponse>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var eb ErrorBody
		_ = json.Unmarshal(raw, &eb)
		return &APIError{Status: resp.StatusCode, Code: eb.Error, Message: eb.Message}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("bwfd sent malformed JSON: %w", err)
	}
	return nil
}

// isNotRunning reports whether a dial error means "no daemon on the socket".
// connRefusedOS adds the system's own code where it differs from
// syscall.ECONNREFUSED: on Windows a unix socket nobody listens on answers
// WSAECONNREFUSED, which syscall.ECONNREFUSED does not match there.
func isNotRunning(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.ECONNREFUSED) || connRefusedOS(err)
}

// dialFailedWithoutSocket: the connection could not be made and there is
// no file at the socket path, so no bwfd can be listening, whatever code
// the system gave for the failed dial.
func dialFailedWithoutSocket(err error, socket string) bool {
	var oe *net.OpError
	if !errors.As(err, &oe) || oe.Op != "dial" {
		return false
	}
	_, serr := os.Lstat(socket)
	return errors.Is(serr, fs.ErrNotExist)
}

// Status calls GET /v1/status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, &s)
	return s, err
}

// CreateInvite calls POST /v1/invites. The answer's Invite field holds the
// invite string, a secret to show to the user and never log.
func (c *Client) CreateInvite(ctx context.Context, quotaBytes uint64) (InviteInfo, error) {
	var ii InviteInfo
	err := c.do(ctx, http.MethodPost, "/v1/invites", CreateInviteRequest{QuotaBytes: quotaBytes}, &ii)
	return ii, err
}

// Invite calls GET /v1/invites/{id}.
func (c *Client) Invite(ctx context.Context, id string) (InviteInfo, error) {
	var ii InviteInfo
	err := c.do(ctx, http.MethodGet, "/v1/invites/"+url.PathEscape(id), nil, &ii)
	return ii, err
}

// CancelInvite calls DELETE /v1/invites/{id}.
func (c *Client) CancelInvite(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/invites/"+url.PathEscape(id), nil, nil)
}

// Accept calls POST /v1/accept. invite is a secret; it is sent only in the
// request body.
func (c *Client) Accept(ctx context.Context, invite string, quotaBytes uint64) (Partner, error) {
	return c.AcceptWith(ctx, AcceptRequest{Invite: invite, QuotaBytes: quotaBytes})
}

// AcceptWith calls POST /v1/accept with every field of the request (M7:
// without_proof for a replace invite).
func (c *Client) AcceptWith(ctx context.Context, req AcceptRequest) (Partner, error) {
	var p Partner
	err := c.do(ctx, http.MethodPost, "/v1/accept", req, &p)
	return p, err
}

// Partner calls GET /v1/partners/{ref}. ref is a pairing ID, a unique ID
// prefix of at least 4 characters, an alias or a display name.
func (c *Client) Partner(ctx context.Context, ref string) (Partner, error) {
	var p Partner
	err := c.do(ctx, http.MethodGet, "/v1/partners/"+url.PathEscape(ref), nil, &p)
	return p, err
}

// PartnerAction calls POST /v1/partners/{ref}/{action} (allow-prune,
// replace, unpair) and returns the raw answer.
func (c *Client) PartnerAction(ctx context.Context, ref, action string, body any) (json.RawMessage, error) {
	if body == nil {
		body = struct{}{}
	}
	var raw json.RawMessage
	err := c.do(ctx, http.MethodPost, "/v1/partners/"+url.PathEscape(ref)+"/"+url.PathEscape(action), body, &raw)
	return raw, err
}

// RenameRequest is the body of PUT /v1/partners/{ref}/name (contracts §33).
type RenameRequest struct {
	Name string `json:"name"`
}

// RenamePartner calls PUT /v1/partners/{ref}/name: the friend's name on
// this server. The friend's id does not change. It answers with the
// friend as GET /v1/partners/{ref} shows it.
func (c *Client) RenamePartner(ctx context.Context, ref, name string) (Partner, error) {
	var p Partner
	err := c.do(ctx, http.MethodPut, "/v1/partners/"+url.PathEscape(ref)+"/name", RenameRequest{Name: name}, &p)
	return p, err
}

// Settings calls GET /v1/settings.
func (c *Client) Settings(ctx context.Context) (Settings, error) {
	var s Settings
	err := c.do(ctx, http.MethodGet, "/v1/settings", nil, &s)
	return s, err
}

// UpdateSettings calls PUT /v1/settings with the non-nil fields of s.
func (c *Client) UpdateSettings(ctx context.Context, s Settings) (Settings, error) {
	var out Settings
	err := c.do(ctx, http.MethodPut, "/v1/settings", s, &out)
	return out, err
}

// Diagnose calls GET /v1/diagnose, which may take up to about 15 s (a
// rendezvous check of up to 10 s and echo probes of up to 5 s).
func (c *Client) Diagnose(ctx context.Context) (Diagnosis, error) {
	var d Diagnosis
	err := c.do(ctx, http.MethodGet, "/v1/diagnose", nil, &d)
	return d, err
}

// Events calls GET /v1/events.
func (c *Client) Events(ctx context.Context) (EventList, error) {
	var l EventList
	err := c.do(ctx, http.MethodGet, "/v1/events", nil, &l)
	return l, err
}

// Alerts calls GET /v1/alerts.
func (c *Client) Alerts(ctx context.Context) (AlertList, error) {
	var out AlertList
	err := c.do(ctx, http.MethodGet, "/v1/alerts", nil, &out)
	return out, err
}

// TestAlert calls POST /v1/alerts/test: a test notification to every
// configured destination.
func (c *Client) TestAlert(ctx context.Context) (AlertTestResult, error) {
	var out AlertTestResult
	err := c.do(ctx, http.MethodPost, "/v1/alerts/test", struct{}{}, &out)
	return out, err
}

// Sets calls GET /v1/sets.
func (c *Client) Sets(ctx context.Context) (SetList, error) {
	var out SetList
	err := c.do(ctx, http.MethodGet, "/v1/sets", nil, &out)
	return out, err
}

// CreateSet calls POST /v1/sets.
func (c *Client) CreateSet(ctx context.Context, req SetRequest) (Set, error) {
	var out Set
	err := c.do(ctx, http.MethodPost, "/v1/sets", req, &out)
	return out, err
}

// Set calls GET /v1/sets/{ref}: ref is a set id, a unique id prefix of at
// least 4 hex characters, or a label.
func (c *Client) Set(ctx context.Context, ref string) (Set, error) {
	var out Set
	err := c.do(ctx, http.MethodGet, "/v1/sets/"+url.PathEscape(ref), nil, &out)
	return out, err
}

// UpdateSet calls PUT /v1/sets/{ref} with the non-nil fields of req.
func (c *Client) UpdateSet(ctx context.Context, ref string, req SetRequest) (Set, error) {
	var out Set
	err := c.do(ctx, http.MethodPut, "/v1/sets/"+url.PathEscape(ref), req, &out)
	return out, err
}

// DeleteSet calls DELETE /v1/sets/{ref}. It removes the definition only;
// no data is deleted. It returns the definition removed.
func (c *Client) DeleteSet(ctx context.Context, ref string) (Set, error) {
	var out Set
	err := c.do(ctx, http.MethodDelete, "/v1/sets/"+url.PathEscape(ref), nil, &out)
	return out, err
}

// Recovery calls GET /v1/recovery.
func (c *Client) Recovery(ctx context.Context) (RecoveryStatus, error) {
	var out RecoveryStatus
	err := c.do(ctx, http.MethodGet, "/v1/recovery", nil, &out)
	return out, err
}

// RecoveryInit calls POST /v1/recovery/init: it creates the household key.
func (c *Client) RecoveryInit(ctx context.Context) (RecoveryStatus, error) {
	var out RecoveryStatus
	err := c.do(ctx, http.MethodPost, "/v1/recovery/init", struct{}{}, &out)
	return out, err
}

// RecoverySheet calls POST /v1/recovery/sheet. The answer contains the
// household key as words: show it to the user and keep it nowhere else.
func (c *Client) RecoverySheet(ctx context.Context) (RecoverySheet, error) {
	var out RecoverySheet
	err := c.do(ctx, http.MethodPost, "/v1/recovery/sheet", struct{}{}, &out)
	return out, err
}

// RecoveryChallenge calls POST /v1/recovery/challenge.
func (c *Client) RecoveryChallenge(ctx context.Context) (RecoveryChallenge, error) {
	var out RecoveryChallenge
	err := c.do(ctx, http.MethodPost, "/v1/recovery/challenge", struct{}{}, &out)
	return out, err
}

// RecoveryConfirm calls POST /v1/recovery/confirm.
func (c *Client) RecoveryConfirm(ctx context.Context, req RecoveryConfirmRequest) (RecoveryConfirmResult, error) {
	var out RecoveryConfirmResult
	err := c.do(ctx, http.MethodPost, "/v1/recovery/confirm", req, &out)
	return out, err
}
