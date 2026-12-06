package control

// Removal notices (contracts §23.2.5, §23.7): the storing box tells the
// partner that its owner removed some of the partner's data there (held
// files, or the whole area). POST /v1/removal carries one notice; the
// status answer repeats the current ones as a fallback. A notice is only
// a claim about the caller's own storage of the answering box's data:
// nothing in it changes any rule on the answering box.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"time"
)

// Removal notice values.
const (
	// MaxRemovals bounds the removals of a status answer.
	MaxRemovals = 8
	// MaxRemovalID is the largest notice id (2^53-1).
	MaxRemovalID = 1<<53 - 1

	RemovalHeld = "held" // held files purged
	RemovalArea = "area" // the whole area deleted

	OverrodeOwnerFreeze  = "owner_freeze"
	OverrodeStorerFreeze = "storer_freeze"
	OverrodeHold         = "hold"
	OverrodeGrace        = "grace"
)

// overrodeOrder is the order of RemovalNotice.Overrode values.
var overrodeOrder = []string{OverrodeOwnerFreeze, OverrodeStorerFreeze, OverrodeHold, OverrodeGrace}

// ErrTooMany is what ServerConfig.Removal returns when the caller sent
// more new notices than the rate bound allows (429 too_many).
var ErrTooMany = errors.New("control: too many removal notices")

// RemovalNotice is one removal record as sent to the partner (the record
// without its delivery state).
type RemovalNotice struct {
	ID           int64     `json:"id"`
	At           time.Time `json:"at"` // the storer's clock; display only
	Kind         string    `json:"kind"`
	Files        int64     `json:"files"`
	Bytes        int64     `json:"bytes"`
	Overrode     []string  `json:"overrode"` // unknown values dropped by the reader
	PairingEnded bool      `json:"pairing_ended"`
}

// check reports what is wrong with a notice ("" if nothing): an id outside
// 1..MaxRemovalID or a negative count. The kind is checked apart: an
// unknown kind is dropped from a status answer and refused in a push.
func (n RemovalNotice) check() string {
	if n.ID < 1 || n.ID > MaxRemovalID {
		return "removal id out of range"
	}
	if n.Files < 0 || n.Bytes < 0 {
		return "negative removal count"
	}
	return ""
}

// knownKind reports whether the notice's kind is one this version knows.
func (n RemovalNotice) knownKind() bool { return n.Kind == RemovalHeld || n.Kind == RemovalArea }

// normalizeOverrode keeps the known values, each once, in their order.
func normalizeOverrode(in []string) []string {
	out := []string{}
	for _, v := range overrodeOrder {
		if slices.Contains(in, v) {
			out = append(out, v)
		}
	}
	return out
}

// checkRemovals validates the removals of a status answer: more than
// MaxRemovals, a bad id or a negative count refuses the whole answer;
// entries of unknown kind are dropped, and unknown overrode values.
func checkRemovals(rs []RemovalNotice) ([]RemovalNotice, string) {
	if len(rs) > MaxRemovals {
		return nil, fmt.Sprintf("more than %d removals in response", MaxRemovals)
	}
	var out []RemovalNotice
	for _, n := range rs {
		if msg := n.check(); msg != "" {
			return nil, msg + " in response"
		}
		if !n.knownKind() {
			continue
		}
		n.Overrode = normalizeOverrode(n.Overrode)
		out = append(out, n)
	}
	return out, ""
}

// dropWeek clears the week fields (an M7 client does not know them).
func (r *StatusResponse) dropWeek() {
	if r.Hold != nil {
		r.Hold.WeekWindowS, r.Hold.WeekMovedBytes = 0, 0
	}
	for i := range r.Repositories {
		r.Repositories[i].WeekMovedBytes = 0
	}
}

type removalAnswer struct {
	ID int64 `json:"id"`
}

// removal handles POST /v1/removal.
func (s *server) removal(w http.ResponseWriter, r *http.Request, pairingID string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var n RemovalNotice
	if err := json.Unmarshal(body, &n); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed JSON")
		return
	}
	if msg := n.check(); msg != "" || !n.knownKind() {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid removal notice")
		return
	}
	n.Overrode = normalizeOverrode(n.Overrode)
	err := s.cfg.Removal(pairingID, n)
	switch {
	case errors.Is(err, ErrTooMany):
		writeError(w, http.StatusTooManyRequests, "too_many", "too many removal notices today; try again later")
	case err != nil:
		s.log.Debug("control removal not recorded", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "the notice could not be recorded; try again later")
	default:
		writeJSON(w, http.StatusOK, removalAnswer{ID: n.ID})
	}
}

// Removal calls POST /v{version}/removal on the partner: this box's owner
// removed some of the partner's data here. An older partner answers 404
// (Unsupported reports it).
func (c *Client) Removal(ctx context.Context, partner netip.Addr, version int, n RemovalNotice) error {
	if n.Overrode == nil {
		n.Overrode = []string{}
	}
	var out removalAnswer
	if err := c.post(ctx, "removal", partner, version, "/removal", n, &out); err != nil {
		return err
	}
	if out.ID != n.ID {
		return &ResponseError{Op: "removal", Partner: partner, Status: http.StatusOK, reason: "the answer names another removal"}
	}
	return nil
}

// RemovalUnsupported reports whether err is an answer that means the
// partner does not know POST /v1/removal: 404, 405 or 501 (contracts
// §23.2.5).
func RemovalUnsupported(err error) bool {
	var re *ResponseError
	if !errors.As(err, &re) {
		return false
	}
	return re.Status == http.StatusNotFound || re.Status == http.StatusMethodNotAllowed || re.Status == http.StatusNotImplemented
}
