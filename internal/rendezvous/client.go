package rendezvous

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Errors. Every non-2xx status maps to one of these; test with errors.Is.
var (
	ErrBadRequest  = errors.New("meeting point: bad request")
	ErrNotFound    = errors.New("meeting point: not found")
	ErrConflict    = errors.New("meeting point: already written with different content")
	ErrGone        = errors.New("meeting point: mailbox deleted")
	ErrTooLarge    = errors.New("meeting point: body too large")
	ErrRateLimited = errors.New("meeting point: rate limited")
	ErrUnavailable = errors.New("meeting point: temporarily unavailable")
	ErrUnknownAPI  = errors.New("meeting point: API not supported by server")
)

// requestTimeout bounds every request that is not a long poll.
const requestTimeout = 30 * time.Second

// longPollSlack is added to a long poll's wait for its request timeout.
const longPollSlack = 15 * time.Second

// maxInfoBody bounds how much of a /v1/info or error response is read, so
// a hostile server cannot feed us megabytes.
const maxInfoBody = 64 << 10

// ClientOptions configures a Client.
type ClientOptions struct {
	HTTPClient *http.Client // nil: a client cloned from http.DefaultTransport (proxy from environment, TLS 1.2 minimum)
	UserAgent  string       // e.g. version.Software(); "" means "bwf"
}

// Client talks to one rendezvous. It never logs. Its errors never contain
// a request URL, because URLs contain mailbox and pair IDs (contracts §0.4).
// It is safe for concurrent use.
type Client struct {
	addr Address
	hc   *http.Client
	ua   string
}

// NewClient returns a client for the rendezvous at addr.
//
// Redirects are never followed, even with a caller-supplied HTTPClient: a
// redirect would send a bearer-token URL to another place. A redirect
// response is reported as ErrUnknownAPI.
func NewClient(addr Address, opts ClientOptions) *Client {
	var hc http.Client
	if opts.HTTPClient != nil {
		hc = *opts.HTTPClient // shallow copy, so we can change CheckRedirect
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		hc.Transport = t
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ua := opts.UserAgent
	if ua == "" {
		ua = "bwf"
	}
	return &Client{addr: addr, hc: &hc, ua: ua}
}

// Info fetches GET /v1/info. Call Info.CheckVersion on the result.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var info Info
	body, err := c.do(ctx, "get info", http.MethodGet, "/v1/info", nil, maxInfoBody, requestTimeout)
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return info, c.wrap("get info", fmt.Errorf("invalid JSON from server: %w", err))
	}
	return info, nil
}

// PutMailbox writes body to a mailbox slot. A repeated PUT of identical
// bytes succeeds (nil error), so retries are safe.
func (c *Client) PutMailbox(ctx context.Context, mailboxID [32]byte, slot Slot, body []byte) error {
	if err := checkSlot(slot); err != nil {
		return c.wrap("put mailbox", err)
	}
	_, err := c.do(ctx, "put mailbox", http.MethodPut, mailboxPath(mailboxID, slot), body, 0, requestTimeout)
	return err
}

// GetMailbox long-polls for up to wait (rounded down to whole seconds and
// clamped to 60 s; 0 means do not wait). The HTTP request gets its own
// timeout of wait + 15 s on top of ctx.
//
// When nothing arrives within wait it returns ErrNotFound; callers loop.
func (c *Client) GetMailbox(ctx context.Context, mailboxID [32]byte, slot Slot, wait time.Duration) ([]byte, error) {
	if err := checkSlot(slot); err != nil {
		return nil, c.wrap("get mailbox", err)
	}
	wait = min(max(wait, 0), MaxWait)
	sec := int64(wait / time.Second)
	path := mailboxPath(mailboxID, slot)
	if sec > 0 {
		path += "?wait=" + strconv.FormatInt(sec, 10)
	}
	return c.do(ctx, "get mailbox", http.MethodGet, path, nil, MaxMailboxBody,
		time.Duration(sec)*time.Second+longPollSlack)
}

// DeleteMailbox deletes a mailbox. It succeeds whether or not the mailbox
// existed.
func (c *Client) DeleteMailbox(ctx context.Context, mailboxID [32]byte) error {
	_, err := c.do(ctx, "delete mailbox", http.MethodDelete, "/v1/mailbox/"+hex.EncodeToString(mailboxID[:]), nil, 0, requestTimeout)
	return err
}

// PutEndpoint publishes an endpoint blob, replacing any earlier one.
func (c *Client) PutEndpoint(ctx context.Context, pairID [32]byte, slot Slot, body []byte) error {
	if err := checkSlot(slot); err != nil {
		return c.wrap("put endpoint", err)
	}
	_, err := c.do(ctx, "put endpoint", http.MethodPut, endpointPath(pairID, slot), body, 0, requestTimeout)
	return err
}

// GetEndpoint fetches an endpoint blob. It returns ErrNotFound if none is
// published.
func (c *Client) GetEndpoint(ctx context.Context, pairID [32]byte, slot Slot) ([]byte, error) {
	if err := checkSlot(slot); err != nil {
		return nil, c.wrap("get endpoint", err)
	}
	return c.do(ctx, "get endpoint", http.MethodGet, endpointPath(pairID, slot), nil, MaxEndpointBody, requestTimeout)
}

func mailboxPath(id [32]byte, slot Slot) string {
	return "/v1/mailbox/" + hex.EncodeToString(id[:]) + "/" + string(rune(slot))
}

func endpointPath(id [32]byte, slot Slot) string {
	return "/v1/endpoints/" + hex.EncodeToString(id[:]) + "/" + string(rune(slot))
}

func checkSlot(s Slot) error {
	if !s.valid() {
		return fmt.Errorf("%w: slot must be 'a' or 'b'", ErrBadRequest)
	}
	return nil
}

// do performs one request and returns the response body of a 2xx answer,
// read up to maxBody bytes (a longer body is an error). Every error is
// wrapped by c.wrap and so names only the host and op.
func (c *Client) do(ctx context.Context, op, method, path string, body []byte, maxBody int64, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.addr.BaseURL()+path, rd)
	if err != nil {
		// The message could quote the URL; report a fixed text instead.
		return nil, c.wrap(op, errors.New("cannot build request"))
	}
	req.Header.Set("User-Agent", c.ua)
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, c.wrap(op, stripURL(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if maxBody == 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxInfoBody))
			return nil, nil
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if err != nil {
			return nil, c.wrap(op, stripURL(err))
		}
		if int64(len(b)) > maxBody {
			return nil, c.wrap(op, fmt.Errorf("%w: response larger than %d bytes", ErrTooLarge, maxBody))
		}
		return b, nil
	}

	// An error. Read the JSON code, which tells 404 not_found from 404
	// unknown_api. The server's message text is not used: a hostile server
	// could put anything in it.
	var eb errorBody
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxInfoBody))
	_ = json.Unmarshal(raw, &eb)
	return nil, &StatusError{
		Host:       c.addr.HostPort(),
		Op:         op,
		Status:     resp.StatusCode,
		Code:       eb.Error,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		err:        sentinelFor(resp.StatusCode, eb.Error),
	}
}

// wrap prefixes err with the host and op: "meeting point HOST: OP: ERR".
func (c *Client) wrap(op string, err error) error {
	return fmt.Errorf("meeting point %s: %s: %w", c.addr.HostPort(), op, err)
}

// stripURL removes the request URL from a *url.Error, keeping the inner
// error (which still works with errors.Is, for example for
// context.DeadlineExceeded). The URL contains IDs (contracts §0.4).
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// sentinelFor maps an HTTP status and error code to a sentinel error.
func sentinelFor(status int, code string) error {
	switch status {
	case http.StatusBadRequest:
		return ErrBadRequest
	case http.StatusNotFound:
		if code == "unknown_api" {
			return ErrUnknownAPI
		}
		return ErrNotFound
	case http.StatusMethodNotAllowed:
		return ErrUnknownAPI
	case http.StatusConflict:
		return ErrConflict
	case http.StatusGone:
		return ErrGone
	case http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case http.StatusTooManyRequests:
		return ErrRateLimited
	}
	switch {
	case status >= 500:
		return ErrUnavailable
	case status >= 300 && status < 400:
		return ErrUnknownAPI // a redirect: not a bwf rendezvous at this address
	default:
		return ErrBadRequest // any other 4xx (or 1xx)
	}
}

// parseRetryAfter parses a Retry-After header given in seconds. It returns
// 0 if the header is missing or not a number of seconds.
func parseRetryAfter(v string) time.Duration {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// StatusError is returned for every non-2xx response. It unwraps to one of
// the Err* sentinels.
type StatusError struct {
	Host       string        // the rendezvous, as host[:port]
	Op         string        // for example "get mailbox"
	Status     int           // HTTP status
	Code       string        // the JSON "error" code, if any
	RetryAfter time.Duration // from Retry-After, 0 if absent
	err        error         // sentinel
}

// Error returns, for example,
// "meeting point example.org: get mailbox: meeting point: mailbox deleted (HTTP 410)".
func (e *StatusError) Error() string {
	return fmt.Sprintf("meeting point %s: %s: %v (HTTP %d)", e.Host, e.Op, e.err, e.Status)
}

// Unwrap returns the sentinel error.
func (e *StatusError) Unwrap() error { return e.err }

// RetryAfter returns the server's Retry-After for a 429 or 503 error.
func RetryAfter(err error) (time.Duration, bool) {
	var se *StatusError
	if errors.As(err, &se) && se.RetryAfter > 0 {
		return se.RetryAfter, true
	}
	return 0, false
}
