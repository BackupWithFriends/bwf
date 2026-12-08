package e2e

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// forwarderFailBound is how long a forwarder connection may take to fail
// when the tunnel is down (plan §8.3: "fail fast, not hang forever").
const forwarderFailBound = 30 * time.Second

// TestStorageForwarder covers plan §8.3: the repository URL of a pairing
// stays the same when bwfd restarts (and restic keeps working), and when
// the partner is gone a connection to the forwarder fails within a
// bounded time and restic reports a clear, visible error instead of
// hanging silently.
func TestStorageForwarder(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	pAB, _ := w.pair(a, b, 500_000_000, 500_000_000) // A's view of B first
	url := pAB.RepoURL
	if !strings.HasPrefix(url, "rest:http://"+w.loopbackAddr(2)+":") {
		t.Fatalf("A's repository URL %q does not use the forwarder bind %s", url, w.loopbackAddr(2))
	}
	// A second partner, so that A has two forwarder ports: a restart must
	// keep each pairing's own port, not just hand out 8431 again.
	c := w.startStorageBox("Carol's Server", 4)
	pAC, _ := w.pair(a, c, 500_000_000, 500_000_000)
	if pAC.RepoURL == url {
		t.Fatalf("A's two partners share the repository URL %q", url)
	}

	src := filepath.Join(t.TempDir(), "src")
	genTree(t, src, 1_000_000, 31)
	r := newRestic(t, url, "pw")
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)

	// --- stable across a restart of A ---
	port := a.status().Box.UDPPort
	a.stop()
	// While A's daemon is down nothing listens on the forwarder.
	if _, err := rawHTTP(netDial, strings.TrimPrefix(strings.TrimSuffix(url, "/"), "rest:http://"), "GET", "/config", nil, 5*time.Second); err == nil {
		t.Error("the forwarder still answers with the daemon stopped")
	}
	restart := time.Now()
	a.cfg.UDPPort = &port
	a.start()
	pAB2 := a.waitPartner(b.name, 60*time.Second, restart)
	if pAB2.RepoURL != url || pAB2.Forwarder != pAB.Forwarder {
		t.Fatalf("repository URL changed across a restart: %q -> %q", url, pAB2.RepoURL)
	}
	if pAC2 := a.waitPartner(c.name, 60*time.Second, restart); pAC2.RepoURL != pAC.RepoURL {
		t.Fatalf("second partner's repository URL changed across a restart: %q -> %q", pAC.RepoURL, pAC2.RepoURL)
	}
	// B has to see A again too, then restic works through the same URL.
	b.waitPartner(a.name, 60*time.Second, restart)
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshots after the restart: %s", out)
	}
	r.restoreAndCompare(src)

	// --- partner down: fail fast ---
	b.stop()
	addr := strings.TrimPrefix(strings.TrimSuffix(url, "/"), "rest:http://")
	start := time.Now()
	resp, err := rawHTTP(netDial, addr, "GET", "/config", nil, forwarderFailBound+10*time.Second)
	took := time.Since(start)
	t.Logf("raw request with the partner down: %+v, err=%v, after %v", resp, err, took.Round(time.Millisecond))
	if err == nil && resp.Status == 200 {
		t.Fatal("the forwarder returned a repository config with the partner stopped")
	}
	if took > forwarderFailBound {
		t.Errorf("the forwarder took %v to fail with the tunnel down; want under %v", took, forwarderFailBound)
	}

	// restic itself retries failed requests for a long time, so it is cut
	// off at 45 s; what matters is that it prints a clear error line
	// naming the failure, and has not hung without a word.
	out, err := r.run(45*time.Second, "snapshots")
	t.Logf("restic with the partner down -> %v\n%s", err, out)
	if err == nil {
		t.Fatal("restic succeeded with the partner stopped")
	}
	if strings.TrimSpace(out) == "" {
		t.Error("restic printed nothing in 45 s: a silent hang")
	}
}
