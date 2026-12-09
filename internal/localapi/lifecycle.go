package localapi

// The M7 lifecycle (contracts §22.11): unpair with a grace period, undo,
// delete now, forget; replace a friend's box (invite, confirm, decline);
// block; fetch a set's copy home.

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Pairing statuses (Partner.Status).
const (
	StatusActive   = "active"
	StatusUnpaired = "unpaired"
)

// InviteConfirmNeeded: a replace invite was answered and the new box waits
// for this box's owner to confirm it (contracts §22.5.4).
const InviteConfirmNeeded = "confirm_needed"

// Values of UnpairView.Notified.
const (
	NotifiedYes         = "yes"
	NotifiedPending     = "pending"
	NotifiedUnsupported = "unsupported"
	NotifiedNA          = "n/a"
)

// Values of RecoveryIdentityView.There.
const (
	IdentityRegistered  = "registered"
	IdentityPending     = "pending"
	IdentityConflict    = "conflict"
	IdentityUnsupported = "unsupported"
	IdentityNoKey       = "no_key"
)

// Warning codes of M7 (contracts §22.9). WarnGracePeriod is in types.go.
const (
	WarnUnpairFrozen                = "unpair_frozen"
	WarnUnpairWaitingApproval       = "unpair_waiting_approval"
	WarnUnpairNotifyPending         = "unpair_notify_pending"
	WarnUnpairUnsupported           = "unpair_unsupported"
	WarnUnpairUndoPending           = "unpair_undo_pending"
	WarnReplaceInProgress           = "replace_in_progress"
	WarnBlocked                     = "blocked"
	WarnReplacedRecently            = "replaced_recently"
	WarnCopiesLost                  = "copies_lost"
	WarnReplacedElsewhere           = "replaced_elsewhere"
	WarnRecoveryIdentityUnsupported = "recovery_identity_unsupported"
	WarnRecoveryIdentityConflict    = "recovery_identity_conflict"
	// Set warnings.
	WarnNoOffsite          = "no_offsite"
	WarnFetchNeeded        = "fetch_needed"
	WarnMergePending       = "merge_pending"
	WarnMergeConfigDiffers = "merge_config_differs"
	WarnMergeFailed        = "merge_failed"
)

// UnpairView is an ended pairing on this box (Partner.Unpair).
type UnpairView struct {
	At        time.Time `json:"at"`
	By        string    `json:"by"`     // "me" | "partner"
	Reason    string    `json:"reason"` // "unpaired" | "replaced"
	GraceDays int       `json:"grace_days"`
	// TheirDataDeleteAt is when the partner's data here is deleted
	// (contracts §22.3.5 delete_at); null while frozen, until approved,
	// or after the deletion.
	TheirDataDeleteAt *time.Time `json:"their_data_delete_at"`
	TheirDataDeleted  bool       `json:"their_data_deleted"`
	// TheirDataFrozen is "" | "here" | "partner" | "both".
	TheirDataFrozen string `json:"their_data_frozen"`
	// MyDataDeleteAt is from the partner's last report (display only).
	MyDataDeleteAt    *time.Time `json:"my_data_delete_at"`
	MyDataDeleted     bool       `json:"my_data_deleted"`
	Notified          string     `json:"notified"` // one of the Notified* values
	CancelRequestedAt time.Time  `json:"cancel_requested_at,omitzero"`
	CancelError       string     `json:"cancel_error,omitempty"`
	CanUndo           bool       `json:"can_undo"`
	CanDeleteNow      bool       `json:"can_delete_now"`
	CanForget         bool       `json:"can_forget"`
}

// ReplaceView is a replace in progress or done (Partner.Replace).
type ReplaceView struct {
	InviteID     string         `json:"invite_id,omitempty"` // a pending replace invite
	WithoutProof bool           `json:"without_proof"`
	Candidate    *CandidateView `json:"candidate,omitempty"`
	ReplacedAt   time.Time      `json:"replaced_at,omitzero"` // partner_replaced_at
	// WaitingConfirmation (on the new box): the friend has not confirmed
	// yet.
	WaitingConfirmation bool `json:"waiting_confirmation"`
}

// CandidateView is the new box that answered a replace invite. Its pair
// secret is never shown.
type CandidateView struct {
	PublicKey          string    `json:"public_key"`
	DisplayName        string    `json:"display_name"`
	Software           string    `json:"software,omitempty"`
	VerificationPhrase string    `json:"verification_phrase"`
	Proof              string    `json:"proof"` // "verified" | "none"
	ReceivedAt         time.Time `json:"received_at"`
	ExpiresAt          time.Time `json:"expires_at"`
}

// RecoveryIdentityView is the recovery identity in both directions.
type RecoveryIdentityView struct {
	// There (owner side): one of the Identity* values.
	There string `json:"there"`
	// Here (storer side): the partner registered one here, at
	// RegisteredAt.
	Here         bool      `json:"here"`
	RegisteredAt time.Time `json:"registered_at,omitzero"`
}

// DeleteNowRequest is the body of POST /v1/partners/{ref}/unpair/delete:
// §21.5.2's approval for the whole area.
type DeleteNowRequest struct {
	// Through is the as_of of the Partner.Hold view the user saw.
	Through      *time.Time `json:"through"`
	ConfirmBurst bool       `json:"confirm_burst"`
	// OverrideFreeze: delete although the data is frozen (contracts
	// §23.2.3); refused with 409 while frozen without it.
	OverrideFreeze bool `json:"override_freeze,omitempty"`
}

// DeleteNowResult answers POST /v1/partners/{ref}/unpair/delete.
type DeleteNowResult struct {
	DeletedBytes int64   `json:"deleted_bytes"`
	Partner      Partner `json:"partner"`
	// Overrode lists what the deletion went over ("owner_freeze",
	// "storer_freeze", "hold", "grace").
	Overrode []string `json:"overrode,omitempty"`
}

// ReplaceRequest is the body of POST /v1/partners/{ref}/replace.
type ReplaceRequest struct {
	WithoutProof bool `json:"without_proof"`
}

// ReplaceConfirmRequest is the body of POST
// /v1/partners/{ref}/replace/confirm.
type ReplaceConfirmRequest struct {
	PublicKey  string `json:"public_key"`
	WordsMatch bool   `json:"words_match"`
}

// FetchRequest is the body of POST /v1/sets/{ref}/fetch.
type FetchRequest struct {
	From string `json:"from"` // partner reference
}

// Fetch job kinds and states.
const (
	FetchKindFetch = "fetch"
	FetchKindMerge = "merge"
	FetchRunning   = "running"
	FetchDone      = "done"
	FetchFailed    = "failed"
)

// FetchJob brings a set's copy home from a friend, or merges a friend's
// copy into the local repository (contracts §22.8).
type FetchJob struct {
	ID        string    `json:"id"`
	SetID     string    `json:"set_id"`
	From      string    `json:"from"` // pairing id
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Files     int64     `json:"files"`
	Bytes     int64     `json:"bytes"`
	Damaged   int64     `json:"damaged"`
	Error     string    `json:"error,omitempty"`
}

func partnerPath(ref, action string) string {
	return "/v1/partners/" + url.PathEscape(ref) + "/" + action
}

// Unpair ends the pairing (POST /v1/partners/{ref}/unpair).
func (c *Client) Unpair(ctx context.Context, ref string) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "unpair"), struct{}{}, &out)
	return out, err
}

// UndoUnpair asks the partner to resume (POST .../unpair/cancel).
func (c *Client) UndoUnpair(ctx context.Context, ref string) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "unpair/cancel"), struct{}{}, &out)
	return out, err
}

// DeleteNow deletes the partner's data here (POST .../unpair/delete): of
// an ended pairing, or, for an active one, ends the pairing first
// (contracts §23.2.4). A zero result with no error is the 204 answer: a
// never-connected pairing with nothing stored was removed.
func (c *Client) DeleteNow(ctx context.Context, ref string, req DeleteNowRequest) (DeleteNowResult, error) {
	var out DeleteNowResult
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "unpair/delete"), req, &out)
	return out, err
}

// DismissRemoval hides the partner's removal notice (POST
// .../removal/dismiss, contracts §23.9.2).
func (c *Client) DismissRemoval(ctx context.Context, ref string) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "removal/dismiss"), struct{}{}, &out)
	return out, err
}

// Forget removes an ended pairing after its deletion (POST .../forget).
func (c *Client) Forget(ctx context.Context, ref string) error {
	return c.do(ctx, http.MethodPost, partnerPath(ref, "forget"), struct{}{}, nil)
}

// Replace makes a replace invite for the partner's box (POST
// .../replace). The answer carries the invite string, once.
func (c *Client) Replace(ctx context.Context, ref string, req ReplaceRequest) (InviteInfo, error) {
	var out InviteInfo
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "replace"), req, &out)
	return out, err
}

// ConfirmReplace confirms the waiting candidate (POST .../replace/confirm).
func (c *Client) ConfirmReplace(ctx context.Context, ref string, req ReplaceConfirmRequest) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "replace/confirm"), req, &out)
	return out, err
}

// DeclineReplace drops the waiting candidate (POST .../replace/decline).
func (c *Client) DeclineReplace(ctx context.Context, ref string) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "replace/decline"), struct{}{}, &out)
	return out, err
}

// Block cuts the partner's box off (POST .../block).
func (c *Client) Block(ctx context.Context, ref string) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "block"), struct{}{}, &out)
	return out, err
}

// Unblock lets the partner's box connect again (POST .../unblock).
func (c *Client) Unblock(ctx context.Context, ref string) (Partner, error) {
	var out Partner
	err := c.do(ctx, http.MethodPost, partnerPath(ref, "unblock"), struct{}{}, &out)
	return out, err
}

// FetchSet starts bringing a set's copy home from a friend (POST
// /v1/sets/{ref}/fetch).
func (c *Client) FetchSet(ctx context.Context, ref, from string) (FetchJob, error) {
	var out FetchJob
	err := c.do(ctx, http.MethodPost, "/v1/sets/"+url.PathEscape(ref)+"/fetch", FetchRequest{From: from}, &out)
	return out, err
}

// FetchJob returns a fetch or merge job (GET /v1/fetches/{id}).
func (c *Client) FetchJob(ctx context.Context, id string) (FetchJob, error) {
	var out FetchJob
	err := c.do(ctx, http.MethodGet, "/v1/fetches/"+url.PathEscape(id), nil, &out)
	return out, err
}

// CancelFetch stops a running job (POST /v1/fetches/{id}/cancel).
func (c *Client) CancelFetch(ctx context.Context, id string) (FetchJob, error) {
	var out FetchJob
	err := c.do(ctx, http.MethodPost, "/v1/fetches/"+url.PathEscape(id)+"/cancel", struct{}{}, &out)
	return out, err
}

// SoleFriend returns the friend a person is offered as the default when
// choosing destinations: the one partner whose pairing is active and not
// blocked, when there is exactly one (owner decision of 2026-12-09,
// contracts §25.3). With none or several it returns false.
func SoleFriend(partners []Partner) (Partner, bool) {
	var found Partner
	n := 0
	for _, p := range partners {
		if p.Status == StatusActive && p.BlockedAt.IsZero() {
			found = p
			n++
		}
	}
	return found, n == 1
}
