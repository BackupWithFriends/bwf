package control

// The delete hold over the control API (contracts §21.3): the hold report
// in GET /v1/status, POST /v1/hold (the owner's wishes for its own area on
// the storer) and POST /v1/hold/put-back. Everything is additive: the
// control version stays 1, and a storer without the hold has no "hold"
// in its status answer and answers the new paths 404 unknown_api.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

// MaxCorruptObjects is the most corrupt object names a status entry may
// list (contracts §21.3.1).
const MaxCorruptObjects = 16

// Hold setting limits, repeated from internal/state (no import between
// the two, contracts §0.2).
const (
	minHoldDays = 7
	maxHoldDays = 365
)

// putBackTimeout bounds one put-back call (the storer works at most 20 s).
const putBackTimeout = 2 * time.Minute

// ErrNotFrozen, wrapped by ServerConfig.PutBack's error, answers 409
// not_frozen; ErrBadHold, wrapped by ServerConfig.Hold's, answers 400.
var (
	ErrNotFrozen = errors.New("the area is not frozen")
	ErrBadHold   = errors.New("invalid hold request")
)

var objectNameRE = regexp.MustCompile(`^(data|index|keys|snapshots)/[0-9a-f]{64}$`)

// ValidObjectName reports whether s is "<type>/<64 hex>" of a type that
// can be held or repaired.
func ValidObjectName(s string) bool { return objectNameRE.MatchString(s) }

// HoldValue is a hold setting: exactly one of Days (7..365) or
// UntilApproved.
type HoldValue struct {
	Days          int  `json:"days,omitempty"`
	UntilApproved bool `json:"until_approved,omitempty"`
}

// Valid reports whether exactly one field is set and Days is in range.
func (v HoldValue) Valid() bool {
	if v.UntilApproved {
		return v.Days == 0
	}
	return v.Days >= minHoldDays && v.Days <= maxHoldDays
}

// HoldPending is a change of a setting that is not in force yet.
// EffectiveAt nil: it waits for the storer's approval.
type HoldPending struct {
	Value       HoldValue  `json:"value"`
	RecordedAt  time.Time  `json:"recorded_at"`
	EffectiveAt *time.Time `json:"effective_at"`
}

// HoldSetting is one side's setting as the storer applies it. Known is
// used in the owner record only: false until the owner's first push.
type HoldSetting struct {
	Known   bool         `json:"known,omitempty"`
	Value   HoldValue    `json:"value"`
	Since   time.Time    `json:"since"`
	Pending *HoldPending `json:"pending"`
}

// HoldReport is the "hold" object of the status answer, and the answer of
// POST /v1/hold (contracts §21.3.1). Times are the storer's.
type HoldReport struct {
	Storer           HoldSetting `json:"storer"`
	Owner            HoldSetting `json:"owner"`
	Effective        HoldValue   `json:"effective"`
	FrozenByOwner    bool        `json:"frozen_by_owner"`
	FrozenByOwnerAt  *time.Time  `json:"frozen_by_owner_at"`
	FrozenByStorer   bool        `json:"frozen_by_storer"`
	FrozenByStorerAt *time.Time  `json:"frozen_by_storer_at"`
	ApprovedThrough  *time.Time  `json:"approved_through"`
	HeldBytes        int64       `json:"held_bytes"`
	HeldFiles        int64       `json:"held_files"`
	OldestHeldAt     *time.Time  `json:"oldest_held_at"`
	NextPurgeAt      *time.Time  `json:"next_purge_at"`
	WindowS          int64       `json:"window_s"`
	MovedBytes       int64       `json:"moved_bytes"`
	MovedSnapshots   int64       `json:"moved_snapshots"`
	// The week window (contracts §23.3.4); WeekWindowS above 0 is the
	// capability: absent (0) from an M7 or older storer.
	WeekWindowS    int64 `json:"week_window_s,omitempty"`
	WeekMovedBytes int64 `json:"week_moved_bytes,omitempty"`
	// The first-data window (contracts §25.6.3), about the caller's area
	// on the answering box: FirstDataAt is when it first held backup data
	// (omitted until then); ChangesAtOnce is true while it has held none,
	// so hold changes apply there at once. Both are absent from an older
	// storer (the delay applies there). The owner only shows them: no rule
	// on the owner's side reads them.
	FirstDataAt   *time.Time `json:"first_data_at,omitempty"`
	ChangesAtOnce bool       `json:"changes_at_once,omitempty"`
}

// Frozen reports whether either freeze flag is set.
func (h HoldReport) Frozen() bool { return h.FrozenByOwner || h.FrozenByStorer }

// check validates a partner's hold report; it returns what is wrong or "".
func (h HoldReport) check() string {
	for _, v := range []HoldValue{h.Storer.Value, h.Owner.Value, h.Effective} {
		if !v.Valid() {
			return "invalid hold setting in response"
		}
	}
	for _, p := range []*HoldPending{h.Storer.Pending, h.Owner.Pending} {
		if p != nil && !p.Value.Valid() {
			return "invalid pending hold setting in response"
		}
	}
	if h.HeldBytes < 0 || h.HeldFiles < 0 || h.WindowS < 0 || h.MovedBytes < 0 || h.MovedSnapshots < 0 ||
		h.WeekWindowS < 0 || h.WeekMovedBytes < 0 {
		return "negative hold counts in response"
	}
	return ""
}

// HoldRequest is the body of POST /v1/hold: the caller's full wishes for
// its own area. Both fields are required.
type HoldRequest struct {
	Setting *HoldValue `json:"setting"`
	Freeze  *bool      `json:"freeze"`
}

// PutBackResult is the answer of POST /v1/hold/put-back.
type PutBackResult struct {
	PutBack      int64 `json:"put_back"`
	PutBackBytes int64 `json:"put_back_bytes"`
	AlreadyThere int64 `json:"already_there"`
	Damaged      int64 `json:"damaged"`
	// Failed: held files that could not be moved back (an I/O error on
	// the storer); they stay held and are not in Remaining.
	Failed    int64 `json:"failed"`
	Remaining int64 `json:"remaining"`
}

type putBackRequest struct {
	Repositories []string `json:"repositories"`
}

// readBody reads a request body of at most maxBody bytes, answering the
// error itself; ok false means it did.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body is larger than 4096 bytes")
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return nil, false
	}
	return body, true
}

// hold handles POST /v1/hold.
func (s *server) hold(w http.ResponseWriter, r *http.Request, pairingID string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req HoldRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed JSON")
		return
	}
	if req.Setting == nil || req.Freeze == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "setting and freeze are required")
		return
	}
	if !req.Setting.Valid() {
		writeError(w, http.StatusBadRequest, "bad_request", "setting must be days from 7 to 365, or until_approved")
		return
	}
	rep, err := s.cfg.Hold(pairingID, req)
	switch {
	case errors.Is(err, ErrBadHold):
		writeError(w, http.StatusBadRequest, "bad_request", "invalid hold request")
	case err != nil:
		s.log.Debug("control hold not available", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "your repository on this server is not being served yet; try again later")
	default:
		writeJSON(w, http.StatusOK, rep)
	}
}

// putBack handles POST /v1/hold/put-back.
func (s *server) putBack(w http.ResponseWriter, r *http.Request, pairingID string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req putBackRequest
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "malformed JSON")
			return
		}
	}
	if len(req.Repositories) > MaxPutBackRepositories {
		writeError(w, http.StatusBadRequest, "bad_request", "too many repositories")
		return
	}
	for _, id := range req.Repositories {
		if !validRepoID(id) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid repository id")
			return
		}
	}
	res, err := s.cfg.PutBack(r.Context(), pairingID, req.Repositories)
	switch {
	case errors.Is(err, ErrNotFrozen):
		writeError(w, http.StatusConflict, "not_frozen", "put back needs your data on this server to be frozen")
	case err != nil:
		s.log.Debug("control put back failed", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "your repository on this server is not being served yet; try again later")
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// Hold calls POST /v{version}/hold on the partner.
func (c *Client) Hold(ctx context.Context, partner netip.Addr, version int, req HoldRequest) (HoldReport, error) {
	var rep HoldReport
	if err := c.post(ctx, "hold", partner, version, "/hold", req, &rep); err != nil {
		return HoldReport{}, err
	}
	if msg := rep.check(); msg != "" {
		return HoldReport{}, &ResponseError{Op: "hold", Partner: partner, Status: http.StatusOK, reason: msg}
	}
	return rep, nil
}

// PutBack calls POST /v{version}/hold/put-back on the partner (empty
// repos: all of the caller's repositories there).
func (c *Client) PutBack(ctx context.Context, partner netip.Addr, version int, repos []string) (PutBackResult, error) {
	ctx, cancel := context.WithTimeout(ctx, putBackTimeout)
	defer cancel()
	if repos == nil {
		repos = []string{}
	}
	var res PutBackResult
	if err := c.post(ctx, "put-back", partner, version, "/hold/put-back", putBackRequest{Repositories: repos}, &res); err != nil {
		return PutBackResult{}, err
	}
	if res.PutBack < 0 || res.PutBackBytes < 0 || res.AlreadyThere < 0 || res.Damaged < 0 || res.Failed < 0 || res.Remaining < 0 {
		return PutBackResult{}, &ResponseError{Op: "put-back", Partner: partner, Status: http.StatusOK, reason: "negative counts in response"}
	}
	return res, nil
}

// post sends a JSON POST to the partner's control API and decodes a 200
// answer of at most maxPostBody bytes into out.
func (c *Client) post(ctx context.Context, op string, partner netip.Addr, version int, path string, in, out any) error {
	if version < 1 {
		version = 1
	}
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("control: encode %s request: %w", op, err)
	}
	u := "http://" + net.JoinHostPort(partner.String(), strconv.Itoa(Port)) + "/v" + strconv.Itoa(version) + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("control: build %s request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("control %s to %s: %w", op, partner, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPostBody+1))
	if err != nil {
		return fmt.Errorf("control %s to %s: read response: %w", op, partner, err)
	}
	if len(body) > maxPostBody {
		return &ResponseError{Op: op, Partner: partner, Status: resp.StatusCode,
			reason: fmt.Sprintf("response larger than %d bytes", maxPostBody)}
	}
	if resp.StatusCode != http.StatusOK {
		return responseError(op, partner, resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &ResponseError{Op: op, Partner: partner, Status: resp.StatusCode, reason: "malformed response"}
	}
	return nil
}
