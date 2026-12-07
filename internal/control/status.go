package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"
)

// maxStatusBody is the largest status response accepted (contracts
// §23.5.2): the worst-case entry is about 1.9 KB, so 1025 entries fit in
// about 1.9 MiB. legacyMaxStatusBody is what an M5..M7 client accepts.
const (
	maxStatusBody       = 4 << 20
	legacyMaxStatusBody = 64 << 10
)

// maxPostBody is the largest answer accepted to a POST (hold, put back,
// unpair, removal): each is a small fixed object.
const maxPostBody = 64 << 10

// Repository counts of a status answer (contracts §23.5).
const (
	// LegacyMaxRepositories is what an M5..M7 client accepts in a status
	// answer ("default" and 15 sets), and what the storer lists for a
	// caller that does not send max_repositories.
	LegacyMaxRepositories = 16
	// MaxRepositoriesCeiling is the most entries a status answer may
	// list: 1 + storage.MaxSetsCeiling (copied; a test compares). A new
	// client asks for it with ?max_repositories=.
	MaxRepositoriesCeiling = 1025
	// MaxPutBackRepositories bounds a put-back request's list (it must
	// fit the 4 KiB body); the owner sends a longer selection in
	// batches.
	MaxPutBackRepositories = 16
)

// ClampMaxRepositories turns the max_repositories query of a status
// request into the caller's limit (contracts §23.5.2): absent or
// malformed means LegacyMaxRepositories; the value is clamped to
// LegacyMaxRepositories..MaxRepositoriesCeiling.
func ClampMaxRepositories(q string) int {
	n, err := strconv.Atoi(q)
	if err != nil {
		return LegacyMaxRepositories
	}
	return min(max(n, LegacyMaxRepositories), MaxRepositoriesCeiling)
}

// RepoStatus describes one of the caller's repositories on the answering
// box (plan §8.2, contracts §18.1, §19.6): "default" (the repository at
// the forwarder's /) or a backup set, named by its id only. The storing
// box never knows a set's label.
type RepoStatus struct {
	// ID names the repository: "default", or a set id (32 hex).
	ID string `json:"id"`
	// UsedBytes is what this repository's stored files count against the
	// quota (4 KiB allocation units, contracts §17.2).
	UsedBytes uint64 `json:"used_bytes"`
	// QuotaBytes is the space the answering box offers the caller for
	// all its repositories together, repeated in every entry: never add
	// up the entries' quotas.
	QuotaBytes uint64 `json:"quota_bytes"`
	// Files is this repository's stored file count; MaxFiles is the
	// pairing's allowance (as QuotaBytes).
	Files    int64 `json:"files"`
	MaxFiles int64 `json:"max_files"`
	// Initialized: the repository's config file exists.
	Initialized bool `json:"repo_initialized"`
	// LastSnapshotAt is the modification time of the newest file in
	// snapshots/, or nil when there is none.
	LastSnapshotAt *time.Time `json:"last_snapshot_at"`
	// AppendOnly is the current policy: deletes are refused.
	AppendOnly bool `json:"append_only"`
	// PruneWindowUntil is always nil (the prune window was replaced by
	// the delete hold, contracts §21). GraceUntil is the ended pairing's
	// deletion time on the answering box (contracts §22.7.4: the unpair
	// report's delete_at); nil while active, frozen, until approved, or
	// deleted.
	PruneWindowUntil *time.Time `json:"prune_window_until"`
	GraceUntil       *time.Time `json:"grace_until"`
	// Scrub is the answering box's last scrub pass over this repository
	// (contracts §19.11); null before the first pass, and from a partner
	// older than M5b slice 2.
	Scrub *ScrubStatus `json:"scrub"`
	// The holding area (contracts §21.3.1; zero from an older partner):
	// this repository's held files (UsedBytes and Files are its served
	// files only), what moved into the hold within the burst window, and
	// its served files in snapshots/ (the burst alert's base). MovedKeys
	// counts key files moved within the window (any is a burst, §21.7).
	HeldBytes      int64 `json:"held_bytes"`
	HeldFiles      int64 `json:"held_files"`
	MovedBytes     int64 `json:"moved_bytes"`
	MovedSnapshots int64 `json:"moved_snapshots"`
	MovedKeys      int64 `json:"moved_keys"`
	SnapshotFiles  int64 `json:"snapshot_files"`
	// WeekMovedBytes is what moved into the hold within the week window
	// (contracts §23.3.4); absent from an M7 or older storer.
	WeekMovedBytes int64 `json:"week_moved_bytes,omitempty"`
}

// ScrubStatus is the result of the last scrub pass over a repository:
// every stored object re-read and compared with its name (its SHA-256).
type ScrubStatus struct {
	LastPassAt   time.Time `json:"last_pass_at"`
	CheckedFiles int       `json:"checked_files"`
	CorruptFiles int       `json:"corrupt_files"`
	// CorruptObjects names up to MaxCorruptObjects of the corrupt files
	// ("data/<64 hex>", sorted), for the owner's repair (contracts
	// §21.8.4). Omitted when empty.
	CorruptObjects []string `json:"corrupt_objects,omitempty"`
}

// StatusTotal is the pairing's whole storage on the answering box: what
// the quota and the file allowance limit (contracts §19.6).
type StatusTotal struct {
	UsedBytes  uint64 `json:"used_bytes"`
	QuotaBytes uint64 `json:"quota_bytes"`
	Files      int64  `json:"files"`
	MaxFiles   int64  `json:"max_files"`
}

// StatusResponse is the 200 answer to GET /v1/status. Total and MaxSets
// were added in M5b; readers ignore unknown fields, so the control
// version stays 1.
type StatusResponse struct {
	// Total is nil from a partner older than M5b (use Totals).
	Total *StatusTotal `json:"total,omitempty"`
	// MaxSets is how many set repositories the partner stores per friend;
	// 0 from an older partner, which stores none.
	MaxSets      int          `json:"max_sets,omitempty"`
	Repositories []RepoStatus `json:"repositories"`
	// Hold is the caller's area's delete hold on the answering box
	// (contracts §21.3.1); nil from an older storer, whose presence is the
	// capability.
	Hold *HoldReport `json:"hold,omitempty"`
	// Lifecycle is the M7 capability (contracts §22.7.4): Lifecycle (1)
	// from a box that serves POST /v1/unpair, /v1/unpair/cancel and
	// /v1/recovery-identity; 0 from an older box.
	Lifecycle int `json:"lifecycle,omitempty"`
	// Unpair is the ended pairing's state on the answering box; nil while
	// the pairing is active there.
	Unpair *UnpairReport `json:"unpair,omitempty"`
	// RecoveryIdentity is what the caller registered on the answering box
	// (contracts §22.4.2); nil when nothing is registered.
	RecoveryIdentity *IdentityReport `json:"recovery_identity,omitempty"`
	// Removals are the answering box's current removal records about the
	// caller's data there, newest last, at most MaxRemovals (contracts
	// §23.2.5): the fallback of POST /v1/removal.
	Removals []RemovalNotice `json:"removals,omitempty"`
}

// Totals returns Total or, for a partner older than M5b, the sum of the
// entries' used_bytes and files with the first entry's quota_bytes and
// max_files (the quota is the pairing's, repeated in each entry).
func (r StatusResponse) Totals() StatusTotal {
	if r.Total != nil {
		return *r.Total
	}
	var t StatusTotal
	for i, e := range r.Repositories {
		t.UsedBytes += e.UsedBytes
		t.Files += e.Files
		if i == 0 {
			t.QuotaBytes, t.MaxFiles = e.QuotaBytes, e.MaxFiles
		}
	}
	return t
}

// ResponseError means the partner's control server answered, but not with
// success: any HTTP status other than 200, or a 200 whose body is not
// what the protocol says. It proves that the tunnel carries traffic both
// ways (the liveness ping counts it as a reply, see Answered).
type ResponseError struct {
	Op      string // "hello" or "status"
	Partner netip.Addr
	Status  int
	// Code is the answer's error code if it looks like one of ours
	// (lowercase letters and '_'), else "". The partner's free-text
	// message is never kept: it is another box's text.
	Code string
	// RetryAfter is a 409 busy answer's retry_after_s (device routes,
	// contracts §24.6); 0 otherwise.
	RetryAfter time.Duration
	// reason replaces the "HTTP n" part for malformed answers.
	reason string
}

func (e *ResponseError) Error() string {
	switch {
	case e.reason != "":
		return fmt.Sprintf("control %s to %s: %s", e.Op, e.Partner, e.reason)
	case e.Code != "":
		return fmt.Sprintf("control %s to %s: HTTP %d (%s)", e.Op, e.Partner, e.Status, e.Code)
	default:
		return fmt.Sprintf("control %s to %s: HTTP %d", e.Op, e.Partner, e.Status)
	}
}

// Answered reports whether err, returned by Hello or Status, means that
// the partner answered at all: nil, a *VersionError or a *ResponseError.
// Transport errors and timeouts are not answers. The daemon's liveness
// ping (contracts §18.2) counts every answer as proof that the tunnel
// works.
func Answered(err error) bool {
	if err == nil {
		return true
	}
	var ve *VersionError
	var re *ResponseError
	return errors.As(err, &ve) || errors.As(err, &re)
}

// Status calls GET http://[partner]:8001/v{version}/status, where version
// is the control API version agreed by hello. ctx bounds the whole call.
// It asks for up to MaxRepositoriesCeiling entries (contracts §23.5.2)
// and accepts up to 4 MiB; with ClientConfig.Legacy it behaves as an M7
// client (no query, 64 KiB, 16 entries, removals ignored).
func (c *Client) Status(ctx context.Context, partner netip.Addr, version int) (StatusResponse, error) {
	if version < 1 {
		version = 1
	}
	u := "http://" + net.JoinHostPort(partner.String(), strconv.Itoa(Port)) + "/v" + strconv.Itoa(version) + "/status"
	limit, maxRepos := maxStatusBody, MaxRepositoriesCeiling
	if c.cfg.Legacy {
		limit, maxRepos = legacyMaxStatusBody, LegacyMaxRepositories
	} else {
		u += "?max_repositories=" + strconv.Itoa(MaxRepositoriesCeiling)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return StatusResponse{}, fmt.Errorf("control: build status request: %w", err)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return StatusResponse{}, fmt.Errorf("control status to %s: %w", partner, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return StatusResponse{}, fmt.Errorf("control status to %s: read response: %w", partner, err)
	}
	if len(body) > limit {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode,
			reason: fmt.Sprintf("response larger than %d bytes", limit)}
	}
	if resp.StatusCode != http.StatusOK {
		return StatusResponse{}, responseError("status", partner, resp.StatusCode, body)
	}
	var sr StatusResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: "malformed response"}
	}
	if c.cfg.Legacy {
		sr.Removals = nil // an M7 box does not know them
		sr.dropWeek()
	}
	if err := checkRepositories(sr.Repositories, maxRepos); err != "" {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: err}
	}
	if sr.Hold != nil {
		if err := sr.Hold.check(); err != "" {
			return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: err}
		}
	}
	if sr.Unpair != nil {
		if err := sr.Unpair.check(); err != "" {
			return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: err}
		}
	}
	if sr.RecoveryIdentity != nil {
		if err := sr.RecoveryIdentity.check(); err != "" {
			return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: err}
		}
	}
	var msg string
	if sr.Removals, msg = checkRemovals(sr.Removals); msg != "" {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: msg}
	}
	return sr, nil
}

// responseError builds the error for a non-200 answer, keeping the error
// code only if it looks like one of ours.
func responseError(op string, partner netip.Addr, status int, body []byte) *ResponseError {
	var eb errorBody
	_ = json.Unmarshal(body, &eb)
	re := &ResponseError{Op: op, Partner: partner, Status: status}
	if eb.Error != "" && isCode(eb.Error) {
		re.Code = eb.Error
	}
	return re
}

// checkRepositories checks a partner's repository list: at most max
// entries, each with a valid id, no id twice, no negative week count. It
// returns what is wrong, or "".
func checkRepositories(rs []RepoStatus, max int) string {
	if len(rs) > max {
		return fmt.Sprintf("more than %d repositories in response", max)
	}
	seen := make(map[string]bool, len(rs))
	for _, r := range rs {
		if !validRepoID(r.ID) {
			return "invalid repository id in response"
		}
		if seen[r.ID] {
			return "duplicate repository id in response"
		}
		seen[r.ID] = true
		if r.WeekMovedBytes < 0 {
			return "negative week count in response"
		}
		if r.Scrub != nil {
			if len(r.Scrub.CorruptObjects) > MaxCorruptObjects {
				return fmt.Sprintf("more than %d corrupt objects in response", MaxCorruptObjects)
			}
			for _, n := range r.Scrub.CorruptObjects {
				if !ValidObjectName(n) {
					return "invalid corrupt object name in response"
				}
			}
		}
	}
	return ""
}

// validRepoID checks a repository id from a partner: 1 to 64 characters
// from [a-z0-9_-]. It is shown to the user and used as a key in the state
// file, so it must not carry anything else.
func validRepoID(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
