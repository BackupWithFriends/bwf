package control

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
)

// ClientConfig configures a Client.
type ClientConfig struct {
	// Software is this box's software string, for example "bwf/0.1.0".
	Software string
	// Versions is the list of control API versions offered; nil means
	// Versions.
	Versions []int
	// Dial opens a TCP connection inside the tunnel, normally
	// func(ctx, ap) { return tnet.DialContextTCPAddrPort(ctx, ap) }.
	// Required.
	Dial func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	// Legacy makes the status call behave as an M7 client's (a test
	// hook, daemon.Config.M7Wire, contracts §23.14): no max_repositories
	// query, at most 64 KiB and 16 entries, removals and the week fields
	// ignored.
	Legacy bool
}

// Client calls a partner's control API through the tunnel.
type Client struct {
	cfg ClientConfig
	hc  *http.Client
}

// NewClient returns a client that dials through cfg.Dial only.
//
// Its transport ignores proxy environment variables (HTTPS_PROXY and the
// like must never redirect traffic meant for the tunnel), opens one
// connection per request, and never uses HTTP/2.
func NewClient(cfg ClientConfig) *Client {
	if cfg.Versions == nil {
		cfg.Versions = Versions
	}
	dial := cfg.Dial
	tr := &http.Transport{
		Proxy:             nil, // never from the environment
		DisableKeepAlives: true,
		// A non-nil, empty map disables HTTP/2.
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			ap, err := netip.ParseAddrPort(addr)
			if err != nil {
				return nil, fmt.Errorf("control: not an IP address and port: %q", addr)
			}
			if dial == nil {
				return nil, errors.New("control: no dialer configured")
			}
			return dial(ctx, ap)
		},
	}
	return &Client{
		cfg: cfg,
		hc: &http.Client{
			Transport: tr,
			// Nothing in the control API redirects; never follow one.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Hello calls POST http://[partner]:8001/v1/hello. ctx bounds the whole
// call; the daemon uses 10 s per attempt.
//
// If the two boxes share no control API version it returns a
// *VersionError naming both lists.
func (c *Client) Hello(ctx context.Context, partner netip.Addr) (HelloResponse, error) {
	reqBody, err := json.Marshal(HelloRequest{ControlVersions: c.cfg.Versions, Software: c.cfg.Software})
	if err != nil {
		return HelloResponse{}, fmt.Errorf("control: encode hello: %w", err)
	}
	u := "http://" + net.JoinHostPort(partner.String(), strconv.Itoa(Port)) + "/v1/hello"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(reqBody))
	if err != nil {
		return HelloResponse{}, fmt.Errorf("control: build hello request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		// The URL holds only the partner's tunnel address, which is not
		// secret, but the inner error is clearer on its own.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return HelloResponse{}, fmt.Errorf("control hello to %s: %w", partner, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return HelloResponse{}, fmt.Errorf("control hello to %s: read response: %w", partner, err)
	}
	if len(body) > maxBody {
		return HelloResponse{}, &ResponseError{Op: "hello", Partner: partner, Status: resp.StatusCode,
			reason: fmt.Sprintf("response larger than %d bytes", maxBody)}
	}

	switch resp.StatusCode {
	case http.StatusOK:
		var hr HelloResponse
		if err := json.Unmarshal(body, &hr); err != nil {
			return HelloResponse{}, &ResponseError{Op: "hello", Partner: partner, Status: resp.StatusCode, reason: "malformed response"}
		}
		// The partner must pick a version from both lists.
		if !slices.Contains(c.cfg.Versions, hr.ControlVersion) || !slices.Contains(hr.ControlVersions, hr.ControlVersion) {
			return HelloResponse{}, &ResponseError{Op: "hello", Partner: partner, Status: resp.StatusCode,
				reason: fmt.Sprintf("partner chose control API version %d, which is not offered", hr.ControlVersion)}
		}
		if !validSoftware(hr.Software) {
			return HelloResponse{}, &ResponseError{Op: "hello", Partner: partner, Status: resp.StatusCode, reason: "invalid software string in response"}
		}
		return hr, nil
	case http.StatusConflict:
		var eb errorBody
		if json.Unmarshal(body, &eb) == nil && eb.Error == "no_common_version" {
			return HelloResponse{}, &VersionError{
				Protocol: "control API",
				Ours:     slices.Clone(c.cfg.Versions),
				Theirs:   eb.ControlVersions,
			}
		}
	}
	// Any other answer. The partner's message text is not shown: it is
	// another box's free text.
	return HelloResponse{}, responseError("hello", partner, resp.StatusCode, body)
}

// isCode reports whether s looks like one of our error codes (lowercase
// letters and '_', at most 32 characters), so that only such text is put
// into an error string.
func isCode(s string) bool {
	if len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= 'a' && s[i] <= 'z' || s[i] == '_') {
			return false
		}
	}
	return true
}
