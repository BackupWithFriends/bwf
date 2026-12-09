package control

// The M7 lifecycle endpoints (contracts §22.7.4): POST /v1/unpair (the
// endpoint reserved since M2), POST /v1/unpair/cancel and POST
// /v1/recovery-identity, and the status report's lifecycle fields.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"time"
)

// Lifecycle is the capability value an M7 box puts at the top level of
// its status answer (StatusResponse.Lifecycle).
const Lifecycle = 1

// Values of UnpairReport.By and Reason.
const (
	// UnpairByOwner: the caller (the owner of the data) ended the pairing.
	UnpairByOwner = "owner"
	// UnpairByStorer: the answering box (the storer) ended it.
	UnpairByStorer = "storer"
	// ReasonUnpaired and ReasonReplaced as in the state record.
	ReasonUnpaired = "unpaired"
	ReasonReplaced = "replaced"
)

// IdentityKeySize is the size of a recovery identity's public key
// (Ed25519).
const IdentityKeySize = ed25519.PublicKeySize

var (
	// ErrCannotResume: the answering box ended the pairing too, or
	// deleted or approved the deletion of the caller's data (409
	// cannot_resume; the error's text is the message).
	ErrCannotResume = errors.New("the pairing cannot be resumed")
	// ErrIdentityConflict: another recovery identity is stored (409
	// identity_conflict).
	ErrIdentityConflict = errors.New("another recovery identity is registered")
	// ErrUnpaired: the pairing has ended on the answering box (409
	// unpaired).
	ErrUnpaired = errors.New("the pairing has ended")
)

// UnpairReport is an ended pairing's state on the storing (answering)
// box, about the caller's area there. Every time is the answering box's
// clock: the caller shows them and uses DeleteAt only for the
// grace_ending_my_data alert, never in a deletion rule (§21.2 G5).
type UnpairReport struct {
	// At is when the answering box recorded the unpair.
	At time.Time `json:"at"`
	// By is UnpairByOwner (the caller ended it) or UnpairByStorer.
	By string `json:"by"`
	// Reason is ReasonUnpaired or ReasonReplaced.
	Reason string `json:"reason"`
	// DeleteAt is when the caller's area is due for deletion there
	// (contracts §22.3.5 delete_at); nil while frozen, in until_approved,
	// or after the deletion.
	DeleteAt *time.Time `json:"delete_at"`
	// Deleted: the caller's area there is gone.
	Deleted bool `json:"deleted"`
	// Frozen: either freeze flag is set (nothing is deleted).
	Frozen bool `json:"frozen"`
	// WaitingApproval: the effective hold is until_approved, so only the
	// storer's owner can delete the area.
	WaitingApproval bool `json:"waiting_approval"`
}

// check returns what is wrong with a partner's report, or "".
func (u UnpairReport) check() string {
	if u.By != UnpairByOwner && u.By != UnpairByStorer {
		return "invalid unpair.by in response"
	}
	if u.Reason != ReasonUnpaired && u.Reason != ReasonReplaced {
		return "invalid unpair.reason in response"
	}
	return ""
}

// IdentityReport is the recovery identity the caller registered on the
// answering box (contracts §22.4.2).
type IdentityReport struct {
	// PublicKey is the Ed25519 public key, 32 bytes (base64 in JSON).
	PublicKey    []byte    `json:"public_key"`
	RegisteredAt time.Time `json:"registered_at"`
}

// check returns what is wrong with a partner's report, or "".
func (r IdentityReport) check() string {
	if len(r.PublicKey) != IdentityKeySize {
		return "invalid recovery_identity in response"
	}
	return ""
}

// ValidIdentityKey reports whether pub can be a recovery identity: 32
// bytes, not all zero.
func ValidIdentityKey(pub []byte) bool {
	return len(pub) == IdentityKeySize && !bytes.Equal(pub, make([]byte, IdentityKeySize))
}

// unpairAnswer is the 200 answer to POST /v1/unpair.
type unpairAnswer struct {
	Unpair *UnpairReport `json:"unpair"`
}

// resumeAnswer is the 200 answer to POST /v1/unpair/cancel.
type resumeAnswer struct {
	Resumed bool `json:"resumed"`
}

// identityRequest is the body of POST /v1/recovery-identity.
type identityRequest struct {
	PublicKey []byte `json:"public_key"`
}

// readObject reads a body that must be a JSON object (unknown fields
// ignored) into v; it answers the error itself and returns false.
func readObject(w http.ResponseWriter, r *http.Request, v any) bool {
	body, ok := readBody(w, r)
	if !ok {
		return false
	}
	if len(bytes.TrimSpace(body)) == 0 || bytes.TrimSpace(body)[0] != '{' {
		writeError(w, http.StatusBadRequest, "bad_request", "the body must be a JSON object")
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed JSON")
		return false
	}
	return true
}

// unpair handles POST /v1/unpair.
func (s *server) unpair(w http.ResponseWriter, r *http.Request, pairingID string) {
	var ignored struct{}
	if !readObject(w, r, &ignored) {
		return
	}
	rep, err := s.cfg.Unpair(pairingID)
	if err != nil {
		s.log.Debug("control unpair failed", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "this server could not record the end of the pairing; try again later")
		return
	}
	writeJSON(w, http.StatusOK, unpairAnswer{Unpair: &rep})
}

// cancelUnpair handles POST /v1/unpair/cancel.
func (s *server) cancelUnpair(w http.ResponseWriter, r *http.Request, pairingID string) {
	var ignored struct{}
	if !readObject(w, r, &ignored) {
		return
	}
	resumed, err := s.cfg.CancelUnpair(pairingID)
	switch {
	case errors.Is(err, ErrCannotResume):
		writeError(w, http.StatusConflict, "cannot_resume", err.Error())
	case err != nil:
		s.log.Debug("control unpair cancel failed", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "this server could not resume the pairing; try again later")
	default:
		writeJSON(w, http.StatusOK, resumeAnswer{Resumed: resumed})
	}
}

// registerIdentity handles POST /v1/recovery-identity.
func (s *server) registerIdentity(w http.ResponseWriter, r *http.Request, pairingID string) {
	var req identityRequest
	if !readObject(w, r, &req) {
		return
	}
	if !ValidIdentityKey(req.PublicKey) {
		writeError(w, http.StatusBadRequest, "bad_request", "public_key must be 32 bytes, not all zero")
		return
	}
	rep, err := s.cfg.RegisterIdentity(pairingID, req.PublicKey)
	switch {
	case errors.Is(err, ErrIdentityConflict):
		writeError(w, http.StatusConflict, "identity_conflict", "this server holds a different recovery identity for you")
	case errors.Is(err, ErrUnpaired):
		writeError(w, http.StatusConflict, "unpaired", "the pairing has ended")
	case err != nil:
		s.log.Debug("control recovery identity failed", "partner_id", pairingID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "unavailable", "this server could not store the recovery identity; try again later")
	default:
		writeJSON(w, http.StatusOK, rep)
	}
}

// Unpair calls POST /v{version}/unpair on the partner: this box ended the
// pairing. It returns the partner's report about this box's area there.
// An older partner answers 501 (a *ResponseError with that Status).
func (c *Client) Unpair(ctx context.Context, partner netip.Addr, version int) (UnpairReport, error) {
	var a unpairAnswer
	if err := c.post(ctx, "unpair", partner, version, "/unpair", struct{}{}, &a); err != nil {
		return UnpairReport{}, err
	}
	if a.Unpair == nil {
		return UnpairReport{}, &ResponseError{Op: "unpair", Partner: partner, Status: http.StatusOK, reason: "no unpair in response"}
	}
	if msg := a.Unpair.check(); msg != "" {
		return UnpairReport{}, &ResponseError{Op: "unpair", Partner: partner, Status: http.StatusOK, reason: msg}
	}
	return *a.Unpair, nil
}

// CancelUnpair calls POST /v{version}/unpair/cancel on the partner. It
// returns true when the partner is active (again). A 409 cannot_resume is
// a *ResponseError with that Code (Conflict); as for every answer, the
// partner's free-text message is not kept, so the caller words its own.
func (c *Client) CancelUnpair(ctx context.Context, partner netip.Addr, version int) (bool, error) {
	var a resumeAnswer
	if err := c.post(ctx, "unpair-cancel", partner, version, "/unpair/cancel", struct{}{}, &a); err != nil {
		return false, err
	}
	return a.Resumed, nil
}

// RegisterIdentity calls POST /v{version}/recovery-identity on the
// partner with this box's recovery identity for that partner. A 409 is a
// *ResponseError with Code "identity_conflict" or "unpaired".
func (c *Client) RegisterIdentity(ctx context.Context, partner netip.Addr, version int, pub []byte) (IdentityReport, error) {
	if !ValidIdentityKey(pub) {
		return IdentityReport{}, errors.New("control: invalid recovery identity")
	}
	var rep IdentityReport
	if err := c.post(ctx, "recovery-identity", partner, version, "/recovery-identity", identityRequest{PublicKey: pub}, &rep); err != nil {
		return IdentityReport{}, err
	}
	if msg := rep.check(); msg != "" {
		return IdentityReport{}, &ResponseError{Op: "recovery-identity", Partner: partner, Status: http.StatusOK, reason: msg}
	}
	return rep, nil
}

// Unsupported reports whether err is a partner's answer that means it
// does not serve a lifecycle endpoint (an older box): 404 unknown_api or
// 501.
func Unsupported(err error) bool {
	var re *ResponseError
	if !errors.As(err, &re) {
		return false
	}
	return re.Status == http.StatusNotImplemented || re.Status == http.StatusNotFound
}

// Conflict returns the error code of a partner's 409 answer, or "".
func Conflict(err error) string {
	var re *ResponseError
	if errors.As(err, &re) && re.Status == http.StatusConflict {
		return re.Code
	}
	return ""
}
