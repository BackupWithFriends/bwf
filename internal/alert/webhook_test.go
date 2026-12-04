package alert

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	cases := map[string]string{
		"https://hooks.slack.com/services/T0/B0/XXXX": "https://*.slack.com/…",
		"https://ntfy.sh/":                       "https://ntfy.sh",
		"http://192.168.1.5:8080/hook?token=abc": "http://192.168.1.5:8080/…",
		"https://user:pw@example.org":            "https://example.org/…",
		"https://example.org#frag":               "https://example.org/…",
		"":                                       "",
		"::not a url":                            "(webhook URL)",
		// The token in the host name (Pipedream and similar).
		"https://eo1a2b3c4d5e6f7.m.pipedream.net":        "https://*.pipedream.net",
		"https://eo1a2b3c4d5e6f7.m.pipedream.net:8443/x": "https://*.pipedream.net:8443/…",
		"http://[fd00::1]:8080/h":                        "http://[fd00::1]:8080/…",
		"http://localhost:9/h":                           "http://localhost:9/…",
	}
	for in, want := range cases {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateWebhookURL(t *testing.T) {
	for _, ok := range []string{"https://example.org/x", "http://127.0.0.1:9/h"} {
		if err := ValidateWebhookURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"ftp://example.org/secret", "example.org/secret", "https:///secret", "https://" + strings.Repeat("a", 3000)} {
		err := ValidateWebhookURL(bad)
		if err == nil {
			t.Errorf("%s accepted", bad)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("error leaks the URL: %v", err)
		}
	}
}

// TestWebhookSend: the body is the documented JSON, with the headers.
func TestWebhookSend(t *testing.T) {
	var got map[string]any
	var ua, ct string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua, ct = r.Header.Get("User-Agent"), r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &got)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	n := Notification{ID: "id1", Box: "Alice", Partner: "Bob", PartnerID: "p1", Condition: Unreachable,
		State: Started, Since: t0, Time: t0, Message: "Bob is gone."}
	n.Fill()
	wh := Webhook{URL: srv.URL + "/hook/secret-token", UserAgent: "bwf/test"}
	if err := wh.Send(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	if ua != "bwf/test" || ct != "application/json" {
		t.Errorf("headers %q %q", ua, ct)
	}
	for _, k := range []string{"schema", "event", "id", "box", "partner", "partner_id", "condition", "repository", "state", "since", "time", "message", "text"} {
		if _, ok := got[k]; !ok {
			t.Errorf("body has no %q: %v", k, got)
		}
	}
	if got["event"] != "alert" || got["state"] != "started" || got["condition"] != "unreachable" || got["time"] != "2026-12-04T10:00:00Z" {
		t.Errorf("body %v", got)
	}
}

// TestWebhookErrorsRedacted: failures (a 500, a redirect, a refused
// connection, a bad host) never show the URL's path or token.
func TestWebhookErrorsRedacted(t *testing.T) {
	const token = "T0KEN-very-secret"
	status := 500
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == 302 {
			http.Redirect(w, r, "/elsewhere/"+token, 302)
			return
		}
		w.WriteHeader(status)
		w.Write([]byte("server error page that mentions " + token))
	}))
	n := Notification{ID: "x", Time: t0}
	check := func(name string, err error, want string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		if strings.Contains(err.Error(), token) {
			t.Errorf("%s: error leaks the token: %v", name, err)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %q does not contain %q", name, err, want)
		}
	}
	wh := Webhook{URL: srv.URL + "/hooks/" + token + "?key=" + token}
	check("500", wh.Send(context.Background(), n), "HTTP 500")
	status = 302
	check("redirect", wh.Send(context.Background(), n), "HTTP 302")
	srv.Close()
	check("refused", wh.Send(context.Background(), n), "webhook http://127.0.0.1")

	// A host that does not resolve: the DNS error names the host only.
	bad := Webhook{URL: "https://" + "no-such-host.invalid/" + token}
	check("dns", bad.Send(context.Background(), n), "no-such-host.invalid")

	// A token in the host name is redacted in the DNS error too.
	hostToken := Webhook{URL: "https://" + strings.ToLower(token) + ".m.no-such-host.invalid/x"}
	err := hostToken.Send(context.Background(), n)
	check("dns, token in the host", err, "*.no-such-host.invalid")
	if strings.Contains(err.Error(), strings.ToLower(token)) {
		t.Errorf("the DNS error leaks the token in the host name: %v", err)
	}

	// A listener that accepts and closes at once.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	eof := Webhook{URL: "http://" + ln.Addr().String() + "/x/" + token}
	check("eof", eof.Send(context.Background(), n), "webhook http://")
}
