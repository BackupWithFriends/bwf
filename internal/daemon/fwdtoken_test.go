package daemon

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/household"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// rawAPIGet returns the body of a local API GET, as sent.
func rawAPIGet(t *testing.T, socket, path string) string {
	t.Helper()
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	resp, err := c.Get("http://bwfd" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	return string(b)
}

// callToken is call with HTTP Basic bwf:token.
func callToken(t *testing.T, fwd, token, method, path string) int {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+fwd+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("bwf", token)
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s via %s: %v", method, path, fwd, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// tokenURL matches a repository URL with a forwarder token.
var tokenURL = regexp.MustCompile(`^rest:http://bwf:([A-Za-z0-9_-]{43})@([^/@]+)/$`)

// TestSystemInstallForwarderToken: in a system install the friends'
// forwarders need a token (contracts §35.4). An administrator's repo_url
// carries it; a caller limited to the status routes sees no repo_url
// and the token nowhere in its answers; the box's own restic gets it in
// its environment. A box that is not a system install is unchanged.
func TestSystemInstallForwarderToken(t *testing.T) {
	t.Parallel()
	var admin atomic.Bool
	admin.Store(true)
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) {
		m5Config(nil)(c)
		c.SystemInstall = true
		c.PeerAdmin = func(net.Conn) bool { return admin.Load() }
	})
	b := w.newBox("Bob", m5Config(nil))
	ctx := context.Background()
	inv, err := a.api.CreateInvite(ctx, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(ctx, inv.Invite, 1_000_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	// Bob is not a system install: no token, as before.
	pb := b.onlyPartner()
	if pb.RepoURL != "rest:http://"+pb.Forwarder+"/" {
		t.Errorf("Bob's repo_url %q", pb.RepoURL)
	}

	// Alice's administrator: the token in repo_url, also per repository,
	// but not in the warning's command.
	var pa localapi.Partner
	pollUntil(t, 15*time.Second, "Alice's first report from Bob", func() bool {
		pa = a.onlyPartner()
		return !pa.MyData.FetchedAt.IsZero() && len(pa.MyData.Repositories) > 0
	})
	m := tokenURL.FindStringSubmatch(pa.RepoURL)
	if m == nil || m[2] != pa.Forwarder {
		t.Fatalf("Alice's repo_url %q (forwarder %s): no token", pa.RepoURL, pa.Forwarder)
	}
	token := m[1]
	if r := pa.MyData.Repositories[0]; r.RepoURL != pa.RepoURL {
		t.Errorf("repository URL %q", r.RepoURL)
	}
	sawWarning := false
	for _, wn := range pa.Warnings {
		if strings.Contains(wn.Message, token) {
			t.Errorf("a warning carries the token: %q", wn.Message)
		}
		if wn.Code == localapi.WarnNotInitialized && strings.Contains(wn.Message, "restic -r rest:http://"+pa.Forwarder+"/ init") {
			sawWarning = true
		}
	}
	if !sawWarning {
		t.Errorf("no initialise warning with the token-less URL: %+v", pa.Warnings)
	}

	// The forwarder: refused without the token, served with it.
	if code, st := call(t, pa.Forwarder, "GET", "/config", nil); code != http.StatusUnauthorized {
		t.Errorf("without the token: %s", st)
	}
	if code := callToken(t, pa.Forwarder, "wrong", "GET", "/config"); code != http.StatusUnauthorized {
		t.Errorf("with a wrong token: %d", code)
	}
	if code := callToken(t, pa.Forwarder, token, "POST", "/?create=true"); code != http.StatusOK {
		t.Errorf("with the token: %d", code)
	}

	// A standard user: status and alerts, no repo_url, no token.
	admin.Store(false)
	for _, path := range []string{"/v1/status", "/v1/alerts"} {
		body := rawAPIGet(t, a.cfg.SocketPath, path)
		if strings.Contains(body, token) || strings.Contains(body, "bwf:") {
			t.Errorf("%s as a standard user carries the token:\n%s", path, body)
		}
		if path == "/v1/status" && (!strings.Contains(body, `"repo_url": ""`) || !strings.Contains(body, pa.Forwarder)) {
			t.Errorf("%s as a standard user:\n%s", path, body)
		}
	}
	admin.Store(true)

	// The box's own restic: the token in the URL, the URL in the
	// environment.
	st := a.d.store.Get()
	p := st.Pairings[0]
	setID := testID(7)
	repo, err := a.d.friendRepoWith(&p, setID, household.Key{})
	if err != nil {
		t.Fatal(err)
	}
	if !repo.URLInEnv || repo.URL != pa.RepoURL+"sets/"+setID+"/" {
		t.Errorf("friend repository %q, in the environment %v", repo.URL, repo.URLInEnv)
	}
	// With restic: it passes the forwarder (the friend answers that the
	// set is not there, not 401), and the error does not carry the token.
	if os.Getenv("BWF_RESTIC") != "" {
		r, err := a.d.resticFor(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Snapshots(ctx, repo)
		if err == nil || !strings.Contains(err.Error(), "repository does not exist") {
			t.Fatalf("snapshots of a set that is not there: %v", err)
		}
		if strings.Contains(err.Error(), token) {
			t.Errorf("restic's error carries the token: %v", err)
		}
	}
	// Bob's box (not a system install) gives restic the URL as before.
	pbp := b.d.store.Get().Pairings[0]
	brepo, err := b.d.friendRepoWith(&pbp, setID, household.Key{})
	if err != nil {
		t.Fatal(err)
	}
	if brepo.URLInEnv || !bytes.HasPrefix([]byte(brepo.URL), []byte("rest:http://"+pb.Forwarder+"/")) {
		t.Errorf("Bob's friend repository %q, in the environment %v", brepo.URL, brepo.URLInEnv)
	}
}

// TestRepoURLToken: the URL forms.
func TestRepoURLToken(t *testing.T) {
	t.Parallel()
	ap := netip.MustParseAddrPort("127.0.0.1:8431")
	if u := repoURLToken(ap, ""); u != "rest:http://127.0.0.1:8431/" {
		t.Errorf("no token: %q", u)
	}
	u := repoURLToken(ap, "TOK")
	if u != "rest:http://bwf:TOK@127.0.0.1:8431/" {
		t.Errorf("token: %q", u)
	}
	for in, want := range map[string]string{
		u:                      "rest:http://127.0.0.1:8431/",
		u + "sets/abc/":        "rest:http://127.0.0.1:8431/sets/abc/",
		repoURL(ap):            repoURL(ap),
		"rest:http://[::1]:1/": "rest:http://[::1]:1/",
		"/local/path":          "/local/path",
		"":                     "",
	} {
		if got := withoutToken(in); got != want {
			t.Errorf("withoutToken(%q) = %q, want %q", in, got, want)
		}
	}
	if a, b := newForwarderToken(), newForwarderToken(); a == b || len(a) != 43 {
		t.Errorf("tokens %q, %q", a, b)
	}
}
