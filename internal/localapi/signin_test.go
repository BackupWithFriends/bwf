package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestWebSignInLinkHidden: the link's URL never shows through fmt or
// slog; only its JSON carries it (contracts §26.8.1).
func TestWebSignInLinkHidden(t *testing.T) {
	const secret = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRET"
	l := WebSignInLink{URL: secret, ExpiresAt: time.Now()}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		if got := fmt.Sprintf(verb, l); strings.Contains(got, "SECRET") || got != signInLinkHidden {
			t.Errorf("Sprintf(%s) = %q", verb, got)
		}
	}
	if got := fmt.Sprint(l, &l); strings.Contains(got, "SECRET") {
		t.Errorf("Sprint = %q", got)
	}
	if l.String() != signInLinkHidden {
		t.Errorf("String = %q", l.String())
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "link", l)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "link", l)
	if strings.Contains(buf.String(), "SECRET") || !strings.Contains(buf.String(), signInLinkHidden) {
		t.Errorf("slog: %s", buf.String())
	}
	b, _ := json.Marshal(l)
	if !strings.Contains(string(b), secret) {
		t.Errorf("JSON should carry the URL: %s", b)
	}
}

// TestClientWebSignInLink checks the path, the body and the decoding.
func TestClientWebSignInLink(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, string(b)
		io.WriteString(w, `{"url":"http://127.0.0.1:1/signin?token=abc","expires_at":"2026-12-07T10:00:00Z"}`)
	})
	c := NewClient(fakeDaemon(t, mux))
	l, err := c.WebSignInLink(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/web/signin-link" || gotBody != "{}" {
		t.Errorf("request %s %s %q", gotMethod, gotPath, gotBody)
	}
	if l.URL != "http://127.0.0.1:1/signin?token=abc" || !l.ExpiresAt.Equal(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("decoded %#v / %s %s", l, l.URL, l.ExpiresAt)
	}
}

func TestWebPlainAddress(t *testing.T) {
	for _, tc := range []struct {
		ws   WebStatus
		want string
	}{
		{WebStatus{Scheme: "http", Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}}, "http://127.0.0.1:8420/"},
		{WebStatus{Addresses: []string{"[::]:8420"}, URLs: []string{"https://192.168.1.5:8420/"}}, "https://127.0.0.1:8420/"},
		{WebStatus{Scheme: "https", Addresses: []string{"0.0.0.0:8420"}}, "https://127.0.0.1:8420/"},
		{WebStatus{Scheme: "https", Addresses: []string{"[::1]:8420"}}, "https://[::1]:8420/"},
		{WebStatus{Scheme: "https", Addresses: []string{"192.168.1.5:8420"}, URLs: []string{"https://192.168.1.5:8420/"}}, "https://192.168.1.5:8420/"},
		{WebStatus{}, ""},
	} {
		if got := WebPlainAddress(tc.ws); got != tc.want {
			t.Errorf("WebPlainAddress(%v) = %q, want %q", tc.ws.Addresses, got, tc.want)
		}
	}
}

// TestValidLinkNext: a link's destination is a page of the web UI only
// (contracts §28.2.1).
func TestValidLinkNext(t *testing.T) {
	for _, p := range []string{"", "/", "/welcome", "/welcome/folders", "/welcome/connect", "/welcome/enrol", "/clients", "/clients/new", "/clients/connections/0123abcd", "/devices", "/snapshots", "/snapshots/0123abcd", "/a-b_c/9", "/" + strings.Repeat("a", 127)} {
		if !ValidLinkNext(p) {
			t.Errorf("ValidLinkNext(%q) = false", p)
		}
	}
	for _, p := range []string{"x", "//x", "/x//y", "http://x", "/x?y", "/x#y", "/X", "/x/../y", "/./x", "/%2e", "/" + strings.Repeat("a", 128), `/x\y`, `\x`, "/x y", "/é", "/x\x00"} {
		if ValidLinkNext(p) {
			t.Errorf("ValidLinkNext(%q) = true", p)
		}
	}
}

// TestWebSignInLinkTo: next is sent; an older bwfd that answers 400 to
// the unknown key gets one retry with {}; an invalid next is not sent.
func TestWebSignInLinkTo(t *testing.T) {
	var bodies []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, strings.TrimSpace(string(b)))
		io.WriteString(w, `{"url":"http://127.0.0.1:1/signin?token=abc","expires_at":"2026-12-07T10:00:00Z","setup":true}`)
	})
	c := NewClient(fakeDaemon(t, mux))
	l, err := c.WebSignInLinkTo(context.Background(), "/snapshots")
	if err != nil || !l.Setup || len(bodies) != 1 || bodies[0] != `{"next":"/snapshots"}` {
		t.Fatalf("WebSignInLinkTo: %v setup=%v bodies %q", err, l.Setup, bodies)
	}
	bodies = nil
	if _, err := c.WebSignInLinkTo(context.Background(), "//evil.example"); !errors.Is(err, ErrBadLinkNext) || len(bodies) != 0 {
		t.Fatalf("bad next: %v, %d calls", err, len(bodies))
	}
}

// TestWebSignInLinkToOlderDaemon: a fake that answers 400 to next; the
// client retries once with {}.
func TestWebSignInLinkToOlderDaemon(t *testing.T) {
	var bodies []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body := strings.TrimSpace(string(b))
		bodies = append(bodies, body)
		if body != "{}" {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"bad_request","message":"json: unknown field \"next\""}`)
			return
		}
		io.WriteString(w, `{"url":"http://127.0.0.1:1/signin?token=abc","expires_at":"2026-12-07T10:00:00Z"}`)
	})
	c := NewClient(fakeDaemon(t, mux))
	l, err := c.WebSignInLinkTo(context.Background(), "/welcome")
	if err != nil || l.URL == "" || len(bodies) != 2 || bodies[0] != `{"next":"/welcome"}` || bodies[1] != "{}" {
		t.Fatalf("older daemon: %v %q", err, bodies)
	}
	// Without next there is nothing to retry: one call, its error.
	bodies = nil
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		bodies = append(bodies, "x")
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"bad_request","message":"no"}`)
	})
	c2 := NewClient(fakeDaemon(t, mux2))
	if _, err := c2.WebSignInLinkTo(context.Background(), ""); err == nil || len(bodies) != 1 {
		t.Fatalf("no next: %v, %d calls", err, len(bodies))
	}
}
