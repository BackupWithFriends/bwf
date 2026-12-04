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

// maxStatusBody is the largest status response accepted. One repository
// takes about 300 bytes, so this leaves room for many (contracts §18.1).
const maxStatusBody = 64 << 10

// MaxRepositories is the most repositories a status response may list.
// Today a pairing has exactly one; the limit leaves room for the planned
// several per pairing while bounding what a partner can make this box
// show and keep (contracts §18.1).
const MaxRepositories = 16

// RepoStatus describes one of the caller's repositories on the answering
// box (plan §8.2, contracts §18.1). Today a pairing has exactly one, with
// ID "default"; the list form leaves room for several.
type RepoStatus struct {
	// ID names the repository; "default" for the one at the forwarder's /.
	ID string `json:"id"`
	// UsedBytes is what the stored files count against the quota (4 KiB
	// allocation units, contracts §17.2).
	UsedBytes uint64 `json:"used_bytes"`
	// QuotaBytes is the space the answering box offers the caller.
	QuotaBytes uint64 `json:"quota_bytes"`
	// Files and MaxFiles are the stored file count and its allowance.
	Files    int64 `json:"files"`
	MaxFiles int64 `json:"max_files"`
	// Initialized: the repository's config file exists.
	Initialized bool `json:"repo_initialized"`
	// LastSnapshotAt is the modification time of the newest file in
	// snapshots/, or nil when there is none.
	LastSnapshotAt *time.Time `json:"last_snapshot_at"`
	// AppendOnly is the current policy: deletes are refused.
	AppendOnly bool `json:"append_only"`
	// PruneWindowUntil and GraceUntil are always nil until M7.
	PruneWindowUntil *time.Time `json:"prune_window_until"`
	GraceUntil       *time.Time `json:"grace_until"`
}

// StatusResponse is the 200 answer to GET /v1/status.
type StatusResponse struct {
	Repositories []RepoStatus `json:"repositories"`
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
func (c *Client) Status(ctx context.Context, partner netip.Addr, version int) (StatusResponse, error) {
	if version < 1 {
		version = 1
	}
	u := "http://" + net.JoinHostPort(partner.String(), strconv.Itoa(Port)) + "/v" + strconv.Itoa(version) + "/status"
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStatusBody+1))
	if err != nil {
		return StatusResponse{}, fmt.Errorf("control status to %s: read response: %w", partner, err)
	}
	if len(body) > maxStatusBody {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode,
			reason: fmt.Sprintf("response larger than %d bytes", maxStatusBody)}
	}
	if resp.StatusCode != http.StatusOK {
		return StatusResponse{}, responseError("status", partner, resp.StatusCode, body)
	}
	var sr StatusResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: "malformed response"}
	}
	if err := checkRepositories(sr.Repositories); err != "" {
		return StatusResponse{}, &ResponseError{Op: "status", Partner: partner, Status: resp.StatusCode, reason: err}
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

// checkRepositories checks a partner's repository list: at most
// MaxRepositories entries, each with a valid id, no id twice. It returns
// what is wrong, or "".
func checkRepositories(rs []RepoStatus) string {
	if len(rs) > MaxRepositories {
		return fmt.Sprintf("more than %d repositories in response", MaxRepositories)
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
