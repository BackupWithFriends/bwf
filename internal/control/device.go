package control

// The control API's device routes (contracts §24.6): a box answers its
// enrolled devices (laptops) on [box tunnel]:8001. A device is identified
// by its tunnel source address, as a partner is, but through its own
// function (ServerConfig.IdentifyDevice): partner routes answer a device
// 403 unknown_peer, device routes answer a partner the same.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits of the device routes.
const (
	maxDeviceBody       = 8 << 10  // request bodies (413 above)
	maxDeviceAnswer     = 64 << 10 // answers the client reads
	deviceCallTimeout   = 10 * time.Second
	MaxDeviceText       = 2000 // error and warning strings from a device, in bytes
	maxDeviceCopies     = 64
	maxDeviceWarnings   = 64
	DeviceSessionBackup = "backup"
	DeviceSessionRead   = "read"
)

// Errors a device handler returns to choose the answer.
var (
	// ErrDeviceBusy answers 409 busy; wrap it in a *BusyError to give
	// the retry time and the reason.
	ErrDeviceBusy = errors.New("busy")
	// ErrDevicePaused answers 409 paused.
	ErrDevicePaused = errors.New("paused")
	// ErrDeviceAwaitingConfirm answers 409 awaiting_confirm: the device
	// continues an earlier set and its owner has not confirmed it yet
	// (contracts §29.12).
	ErrDeviceAwaitingConfirm = errors.New("awaiting_confirm")
	// ErrDeviceUnavailable answers 503 unavailable.
	ErrDeviceUnavailable = errors.New("unavailable")
	// ErrSessionNotFound answers 404 not_found (an unknown or expired
	// session).
	ErrSessionNotFound = errors.New("not_found")
)

// BusyError is a 409 busy with its retry time and its reason, shown to
// the device's user.
type BusyError struct {
	RetryAfter time.Duration
	Reason     string // "the server is tidying this computer's backups (retention)", ...
}

func (e *BusyError) Error() string { return e.Reason }

// Unwrap makes errors.Is(err, ErrDeviceBusy) true.
func (e *BusyError) Unwrap() error { return ErrDeviceBusy }

// SecretString is the set password in a DeviceSession (contracts §24.6;
// the §0.3 pattern). control imports no bwf package, so it has its own.
// Every print, log and text path shows a placeholder; only
// DeviceSession.MarshalJSON writes the value. Reveal is the explicit
// accessor.
type SecretString string

const redacted = "(secret)"

func (s SecretString) String() string                { return redacted }
func (s SecretString) Format(f fmt.State, verb rune) { io.WriteString(f, redacted) }
func (s SecretString) LogValue() slog.Value          { return slog.StringValue(redacted) }
func (s SecretString) MarshalText() ([]byte, error)  { return []byte(redacted), nil }
func (s *SecretString) UnmarshalText(b []byte) error { *s = SecretString(b); return nil }
func (s SecretString) GoString() string              { return redacted }
func (s SecretString) IsZero() bool                  { return s == "" }

// Reveal returns the secret itself. WARNING: only where it must be used
// (restic's stdin on the device, the answer's JSON on the box).
func (s SecretString) Reveal() string { return string(s) }

// DeviceConfig is the 200 answer to GET /v1/device/config.
type DeviceConfig struct {
	DeviceID      string `json:"device_id"` // the box's local id for this device
	Name          string `json:"name"`      // as recorded on the box (renames show here)
	BoxName       string `json:"box_name"`
	SetID         string `json:"set_id"`
	BackupOldDays int    `json:"backup_old_days"` // in force for this device (0: off)
	Paused        bool   `json:"paused"`          // the box's owner paused the device set
	// AwaitingConfirm: the box's owner has not confirmed this device yet
	// (contracts §29.12); it gets no session until then.
	AwaitingConfirm bool `json:"awaiting_confirm,omitempty"`
}

// DeviceStatus is the 200 answer to GET /v1/device/status.
type DeviceStatus struct {
	SetID                 string       `json:"set_id"`
	Snapshots             int          `json:"snapshots"`
	SizeBytes             uint64       `json:"size_bytes"`
	LastSnapshotArrivedAt time.Time    `json:"last_snapshot_arrived_at,omitzero"` // §24.10
	LastPruneAt           time.Time    `json:"last_prune_at,omitzero"`
	Copies                []DeviceCopy `json:"copies"`   // one per destination; never null
	Warnings              []string     `json:"warnings"` // codes of §24.15 the box shows for this set; never null
	// QuotaBytes is the device's storage limit on the box (0 = none),
	// UsedBytes what its repository takes there (what the limit counts),
	// and StoreFull why the box refused one of its uploads within 24
	// hours: "quota" (its own limit), "cap" (the box's space for devices)
	// or "" (contracts §25.2). All absent from an older box.
	QuotaBytes uint64 `json:"quota_bytes,omitempty"`
	UsedBytes  uint64 `json:"used_bytes,omitempty"`
	StoreFull  string `json:"store_full,omitempty"`
}

// StoreFull values (DeviceStatus.StoreFull).
const (
	StoreFullQuota = "quota"
	StoreFullCap   = "cap"
)

// DeviceCopy is one destination of the device set.
type DeviceCopy struct {
	Friend                   string    `json:"friend"` // the friend's name on the box (household-internal)
	State                    string    `json:"state"`  // the mirror state of §19.10.1
	NewestSnapshotMirroredAt time.Time `json:"newest_snapshot_mirrored_at,omitzero"`
	LastCompleteAt           time.Time `json:"last_complete_at,omitzero"`
}

// DeviceSessionRequest is the body of POST /v1/device/session.
type DeviceSessionRequest struct {
	Kind string `json:"kind"` // "backup" | "read"
}

// DeviceSession is the 200 answer to POST /v1/device/session. It carries
// the set's restic password.
type DeviceSession struct {
	ID        string       `json:"session"` // 32 hex, random
	Kind      string       `json:"kind"`
	Password  SecretString `json:"password"` // the set's restic password (§19.2.2)
	Label     string       `json:"label"`    // the set label = the device name, for the bwf-label tag
	SetID     string       `json:"set_id"`
	ExpiresAt time.Time    `json:"expires_at"`
	RenewS    int64        `json:"renew_s"` // renew at least this often (SessionRenew)
}

// MarshalJSON writes the real password. This is the only place a control
// SecretString's value is encoded (contracts §24.6): the box answers the
// device with it, inside the tunnel. No other type embeds a SecretString
// (TestSecretStringOnlyInDeviceSession).
func (s DeviceSession) MarshalJSON() ([]byte, error) {
	type plain struct {
		ID        string    `json:"session"`
		Kind      string    `json:"kind"`
		Password  string    `json:"password"`
		Label     string    `json:"label"`
		SetID     string    `json:"set_id"`
		ExpiresAt time.Time `json:"expires_at"`
		RenewS    int64     `json:"renew_s"`
	}
	return json.Marshal(plain{s.ID, s.Kind, s.Password.Reveal(), s.Label, s.SetID, s.ExpiresAt, s.RenewS})
}

// LogValue keeps a session out of logs: slog's JSON handler would
// otherwise use MarshalJSON and write the password.
func (s DeviceSession) LogValue() slog.Value {
	return slog.GroupValue(slog.String("session", s.ID), slog.String("kind", s.Kind),
		slog.String("set_id", s.SetID), slog.Time("expires_at", s.ExpiresAt))
}

// DeviceRenewal is the 200 answer to POST /v1/device/session/{id}/renew.
type DeviceRenewal struct {
	ExpiresAt time.Time `json:"expires_at"`
}

// DeviceSessionEnd is the body of POST /v1/device/session/{id}/end.
type DeviceSessionEnd struct {
	Result       string    `json:"result"`   // "ok" | "warning" | "failed" | "cancelled"
	Snapshot     string    `json:"snapshot"` // 64 hex, or "" (none written)
	StartedAt    time.Time `json:"started_at"`
	Error        string    `json:"error"`   // ≤ 2000 bytes, sanitized by the box
	Warning      string    `json:"warning"` // ≤ 2000 bytes, sanitized by the box
	FilesNew     int64     `json:"files_new"`
	FilesChanged int64     `json:"files_changed"`
	BytesAdded   int64     `json:"bytes_added"`
}

var (
	hex32RE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hex64RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// check validates an end report as the box receives it and sanitizes its
// strings in place. It returns what is wrong, or "".
func (e *DeviceSessionEnd) check() string {
	switch e.Result {
	case "ok", "warning", "failed", "cancelled":
	default:
		return "result must be ok, warning, failed or cancelled"
	}
	if e.Snapshot != "" && !hex64RE.MatchString(e.Snapshot) {
		return "snapshot must be empty or 64 lowercase hex characters"
	}
	if e.FilesNew < 0 || e.FilesChanged < 0 || e.BytesAdded < 0 {
		return "counts must not be negative"
	}
	e.Error = SanitizeDeviceText(e.Error)
	e.Warning = SanitizeDeviceText(e.Warning)
	return ""
}

// SanitizeDeviceText makes an untrusted string from a device safe to keep
// and show: invalid UTF-8, control characters and the bidirectional
// formatting runes (contracts §4.2) are dropped, and the result is cut to
// MaxDeviceText bytes at a rune boundary.
func SanitizeDeviceText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || isBidi(r) {
			if r == '\n' || r == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		if b.Len()+utf8.RuneLen(r) > MaxDeviceText {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isBidi reports the bidirectional formatting runes (§4.2): U+061C,
// U+200E, U+200F, U+202A..U+202E, U+2066..U+2069; also the zero-width
// and byte-order marks.
func isBidi(r rune) bool {
	switch {
	case r == 0x061c, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200b, r == 0x200c, r == 0x200d, r == 0xfeff:
		return true
	}
	return false
}

// isDevicePath reports whether p is a device route.
func isDevicePath(p string) bool { return strings.HasPrefix(p, "/v1/device/") }

// device routes one device request; the caller was identified as
// deviceID.
func (s *server) device(w http.ResponseWriter, r *http.Request, deviceID string) {
	p := r.URL.Path
	switch {
	case p == "/v1/device/config":
		if s.cfg.DeviceConfig == nil {
			s.unknownAPI(w)
			return
		}
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		c, err := s.cfg.DeviceConfig(deviceID)
		if err != nil {
			s.deviceError(w, deviceID, "config", err)
			return
		}
		writeJSON(w, http.StatusOK, c)
	case p == "/v1/device/status":
		if s.cfg.DeviceStatus == nil {
			s.unknownAPI(w)
			return
		}
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		st, err := s.cfg.DeviceStatus(deviceID)
		if err != nil {
			s.deviceError(w, deviceID, "status", err)
			return
		}
		if st.Copies == nil {
			st.Copies = []DeviceCopy{}
		}
		if st.Warnings == nil {
			st.Warnings = []string{}
		}
		writeJSON(w, http.StatusOK, st)
	case p == "/v1/device/session":
		if s.cfg.DeviceSession == nil {
			s.unknownAPI(w)
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		var req DeviceSessionRequest
		if !readDeviceObject(w, r, &req) {
			return
		}
		if req.Kind != DeviceSessionBackup && req.Kind != DeviceSessionRead {
			writeError(w, http.StatusBadRequest, "bad_request", "kind must be backup or read")
			return
		}
		sess, err := s.cfg.DeviceSession(deviceID, req)
		if err != nil {
			s.deviceError(w, deviceID, "session", err)
			return
		}
		writeJSON(w, http.StatusOK, sess)
	case strings.HasPrefix(p, "/v1/device/session/"):
		rest := strings.TrimPrefix(p, "/v1/device/session/")
		id, op, ok := strings.Cut(rest, "/")
		if !ok || !hex32RE.MatchString(id) || (op != "renew" && op != "end") {
			s.unknownAPI(w)
			return
		}
		if (op == "renew" && s.cfg.DeviceRenew == nil) || (op == "end" && s.cfg.DeviceEnd == nil) {
			s.unknownAPI(w)
			return
		}
		if !allowMethod(w, r, http.MethodPost) {
			return
		}
		if op == "renew" {
			var ignored struct{}
			if !readDeviceObject(w, r, &ignored) {
				return
			}
			rn, err := s.cfg.DeviceRenew(deviceID, id)
			if err != nil {
				s.deviceError(w, deviceID, "renew", err)
				return
			}
			writeJSON(w, http.StatusOK, rn)
			return
		}
		var end DeviceSessionEnd
		if !readDeviceObject(w, r, &end) {
			return
		}
		if msg := end.check(); msg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
		if err := s.cfg.DeviceEnd(deviceID, id, end); err != nil {
			s.deviceError(w, deviceID, "end", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		s.unknownAPI(w)
	}
}

func (s *server) unknownAPI(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "unknown_api", "unknown path or API version")
}

// deviceError answers a device handler's error.
func (s *server) deviceError(w http.ResponseWriter, deviceID, op string, err error) {
	var busy *BusyError
	switch {
	case errors.As(err, &busy):
		secs := int64((busy.RetryAfter + time.Second - 1) / time.Second)
		writeJSON(w, http.StatusConflict, errorBody{Error: "busy", Message: busy.Reason, RetryAfterS: max(secs, 1)})
	case errors.Is(err, ErrDeviceBusy):
		writeJSON(w, http.StatusConflict, errorBody{Error: "busy", Message: "the server is busy with this computer's backups", RetryAfterS: 60})
	case errors.Is(err, ErrDevicePaused):
		writeError(w, http.StatusConflict, "paused", "the server's owner paused this computer's backups")
	case errors.Is(err, ErrDeviceAwaitingConfirm):
		writeError(w, http.StatusConflict, "awaiting_confirm", "the server's owner has not confirmed this computer yet")
	case errors.Is(err, ErrSessionNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such session: it is over")
	case errors.Is(err, ErrDeviceUnavailable):
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the server cannot prepare this computer's repository now; try again later")
	default:
		s.log.Debug("control client request failed", "device_id", deviceID, "op", op, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the server could not answer; try again later")
	}
}

// readDeviceObject reads a JSON object body of at most maxDeviceBody bytes.
func readDeviceObject(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDeviceBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body is larger than 8192 bytes")
			return false
		}
		writeError(w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return false
	}
	t := bytes.TrimSpace(body)
	if len(t) == 0 || t[0] != '{' {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be a JSON object")
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed JSON")
		return false
	}
	return true
}

// DeviceUnsupported reports whether err is a box's 404 unknown_api on a
// device route: the box's bwf is older than device support (§24.17).
func DeviceUnsupported(err error) bool {
	var re *ResponseError
	return errors.As(err, &re) && re.Status == http.StatusNotFound && re.Code == "unknown_api"
}

// DeviceRetryAfter returns the retry time of a 409 busy answer, or 0.
func DeviceRetryAfter(err error) time.Duration {
	var re *ResponseError
	if errors.As(err, &re) && re.Status == http.StatusConflict && re.Code == "busy" {
		return re.RetryAfter
	}
	return 0
}

// DeviceConfig calls GET /v1/device/config on the box.
func (c *Client) DeviceConfig(ctx context.Context, box netip.Addr) (DeviceConfig, error) {
	var out DeviceConfig
	if err := c.deviceCall(ctx, "client config", box, http.MethodGet, "/v1/device/config", nil, &out); err != nil {
		return DeviceConfig{}, err
	}
	if !hex32RE.MatchString(out.DeviceID) || !hex32RE.MatchString(out.SetID) || out.BackupOldDays < 0 {
		return DeviceConfig{}, &ResponseError{Op: "client config", Partner: box, Status: 200, reason: "invalid client config in response"}
	}
	return out, nil
}

// DeviceStatus calls GET /v1/device/status on the box.
func (c *Client) DeviceStatus(ctx context.Context, box netip.Addr) (DeviceStatus, error) {
	var out DeviceStatus
	if err := c.deviceCall(ctx, "client status", box, http.MethodGet, "/v1/device/status", nil, &out); err != nil {
		return DeviceStatus{}, err
	}
	if out.Snapshots < 0 || len(out.Copies) > maxDeviceCopies || len(out.Warnings) > maxDeviceWarnings {
		return DeviceStatus{}, &ResponseError{Op: "client status", Partner: box, Status: 200, reason: "invalid client status in response"}
	}
	for _, w := range out.Warnings {
		if !isCode(w) {
			return DeviceStatus{}, &ResponseError{Op: "client status", Partner: box, Status: 200, reason: "invalid warning code in response"}
		}
	}
	if out.Copies == nil {
		out.Copies = []DeviceCopy{}
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	return out, nil
}

// DeviceSession calls POST /v1/device/session on the box.
func (c *Client) DeviceSession(ctx context.Context, box netip.Addr, req DeviceSessionRequest) (DeviceSession, error) {
	var out struct {
		ID        string    `json:"session"`
		Kind      string    `json:"kind"`
		Password  string    `json:"password"`
		Label     string    `json:"label"`
		SetID     string    `json:"set_id"`
		ExpiresAt time.Time `json:"expires_at"`
		RenewS    int64     `json:"renew_s"`
	}
	if err := c.deviceCall(ctx, "client session", box, http.MethodPost, "/v1/device/session", req, &out); err != nil {
		return DeviceSession{}, err
	}
	if !hex32RE.MatchString(out.ID) || out.Kind != req.Kind || out.Password == "" || !hex32RE.MatchString(out.SetID) ||
		out.RenewS < 1 || out.ExpiresAt.IsZero() {
		return DeviceSession{}, &ResponseError{Op: "client session", Partner: box, Status: 200, reason: "invalid session in response"}
	}
	return DeviceSession{ID: out.ID, Kind: out.Kind, Password: SecretString(out.Password), Label: out.Label,
		SetID: out.SetID, ExpiresAt: out.ExpiresAt, RenewS: out.RenewS}, nil
}

// DeviceRenew calls POST /v1/device/session/{id}/renew on the box.
func (c *Client) DeviceRenew(ctx context.Context, box netip.Addr, sessionID string) (DeviceRenewal, error) {
	if !hex32RE.MatchString(sessionID) {
		return DeviceRenewal{}, errors.New("control: invalid session id")
	}
	var out DeviceRenewal
	if err := c.deviceCall(ctx, "client renew", box, http.MethodPost, "/v1/device/session/"+sessionID+"/renew", struct{}{}, &out); err != nil {
		return DeviceRenewal{}, err
	}
	return out, nil
}

// DeviceEnd calls POST /v1/device/session/{id}/end on the box.
func (c *Client) DeviceEnd(ctx context.Context, box netip.Addr, sessionID string, end DeviceSessionEnd) error {
	if !hex32RE.MatchString(sessionID) {
		return errors.New("control: invalid session id")
	}
	return c.deviceCall(ctx, "client end", box, http.MethodPost, "/v1/device/session/"+sessionID+"/end", end, nil)
}

// deviceCall sends one device request (10 s, an answer of at most 64 KiB).
// out nil expects 204.
func (c *Client) deviceCall(ctx context.Context, op string, box netip.Addr, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, deviceCallTimeout)
	defer cancel()
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("control: encode %s request: %w", op, err)
		}
		rd = bytes.NewReader(b)
	}
	u := "http://" + net.JoinHostPort(box.String(), strconv.Itoa(Port)) + path
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return fmt.Errorf("control: build %s request: %w", op, err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("control %s to %s: %w", op, box, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDeviceAnswer+1))
	if err != nil {
		return fmt.Errorf("control %s to %s: read response: %w", op, box, err)
	}
	if len(body) > maxDeviceAnswer {
		return &ResponseError{Op: op, Partner: box, Status: resp.StatusCode,
			reason: fmt.Sprintf("response larger than %d bytes", maxDeviceAnswer)}
	}
	want := http.StatusOK
	if out == nil {
		want = http.StatusNoContent
	}
	if resp.StatusCode != want {
		re := responseError(op, box, resp.StatusCode, body)
		if resp.StatusCode == http.StatusConflict {
			var eb errorBody
			if json.Unmarshal(body, &eb) == nil && eb.RetryAfterS > 0 {
				re.RetryAfter = time.Duration(min(eb.RetryAfterS, 3600)) * time.Second
			}
		}
		return re
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return &ResponseError{Op: op, Partner: box, Status: resp.StatusCode, reason: "malformed response"}
		}
	}
	return nil
}
