package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// WebhookTimeout bounds one webhook delivery.
const WebhookTimeout = 15 * time.Second

// MaxWebhookURL is the longest webhook URL accepted.
const MaxWebhookURL = 2048

// Webhook delivers notifications as a JSON POST (contracts §18.5).
type Webhook struct {
	// URL is the full webhook URL. It is a secret: it usually carries
	// an access token. Never log it; use RedactURL.
	URL string
	// UserAgent is sent as User-Agent, for example "bwf/0.1.0".
	UserAgent string
	// Client is the HTTP client; nil means a client with WebhookTimeout
	// that never follows redirects.
	Client *http.Client
}

// defaultWebhookClient follows no redirects (a redirect could send the
// alert, or the request's URL, somewhere the user did not choose) and uses
// the proxy from the environment, like other outgoing HTTPS.
var defaultWebhookClient = &http.Client{
	Timeout: WebhookTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// ValidateWebhookURL checks a webhook URL: http or https, a host, at most
// MaxWebhookURL bytes. Its error never contains the URL.
func ValidateWebhookURL(raw string) error {
	if len(raw) > MaxWebhookURL {
		return fmt.Errorf("the webhook URL is longer than %d bytes", MaxWebhookURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("the webhook URL is not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("the webhook URL must start with https:// or http://")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("the webhook URL has no host")
	}
	return nil
}

// RedactURL shows a webhook URL without its secret parts: scheme and host
// (with port), then "/…" if anything followed. User information, path,
// query and fragment are dropped, and so is all but the last two labels
// of a longer host name (RedactHost): some services put the token in the
// host name (https://<token>.m.pipedream.net). A URL that does not parse
// is shown as "(webhook URL)".
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(webhook URL)"
	}
	host := RedactHost(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // an IPv6 literal
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	s := u.Scheme + "://" + host
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		s += "/…"
	}
	return s
}

// RedactHost shows a host name as "*." and its last two labels
// ("*.slack.com" for hooks.slack.com), which is enough to tell services
// apart without showing a token kept in the leftmost labels. IP addresses
// and names of one or two labels are shown as they are.
func RedactHost(host string) string {
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(labels) <= 2 {
		return host
	}
	return "*." + strings.Join(labels[len(labels)-2:], ".")
}

// Target is how this destination is shown to the user.
func (w Webhook) Target() string { return RedactURL(w.URL) }

// Send POSTs n as JSON. Any 2xx answer is success. Errors name the webhook
// only as RedactURL shows it and never include the answer's body.
func (w Webhook) Send(ctx context.Context, n Notification) error {
	body, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("webhook: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return w.errorf("invalid URL")
	}
	req.Header.Set("Content-Type", "application/json")
	if w.UserAgent != "" {
		req.Header.Set("User-Agent", w.UserAgent)
	}
	hc := w.Client
	if hc == nil {
		hc = defaultWebhookClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		// *url.Error embeds the full URL; keep only the inner error.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return w.errorf("%v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return w.errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// errorf builds a delivery error that names the webhook by its redacted
// form. As a second guard, any copy of the URL or of its path that an
// inner error might carry is replaced.
func (w Webhook) errorf(format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if w.URL != "" {
		msg = strings.ReplaceAll(msg, w.URL, RedactURL(w.URL))
		if u, err := url.Parse(w.URL); err == nil {
			for _, part := range []string{u.EscapedPath(), u.Path, u.RawQuery} {
				if len(part) > 1 {
					msg = strings.ReplaceAll(msg, part, "/…")
				}
			}
			// DNS and dial errors name the host ("lookup <host>: no
			// such host"), which may carry the token too.
			if h := u.Hostname(); h != "" && RedactHost(h) != h {
				msg = strings.ReplaceAll(msg, h, RedactHost(h))
			}
		}
	}
	return fmt.Errorf("webhook %s: %s", RedactURL(w.URL), msg)
}
