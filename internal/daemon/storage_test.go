package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/storage"
	"github.com/backupwithfriends/bwf/internal/testnet"
)

func TestRepoURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"127.0.0.1:8431", "rest:http://127.0.0.1:8431/"},
		{"192.168.1.5:8432", "rest:http://192.168.1.5:8432/"},
		{"[::1]:8431", "rest:http://[::1]:8431/"},
		{"[fd00::5]:8431", "rest:http://[fd00::5]:8431/"},
		{"0.0.0.0:8431", "rest:http://127.0.0.1:8431/"},
		{"[::]:8431", "rest:http://[::1]:8431/"},
	} {
		if got := repoURL(netip.MustParseAddrPort(tc.in)); got != tc.want {
			t.Errorf("repoURL(%s) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

// setBind changes a box's forwarder bind address, to an address from
// testnet.Addr (newBox already gave the box one of its own: every state
// file allocates from 8431).
func (b *testBox) setBind(ip string) {
	b.t.Helper()
	needLoopback(b.t, ip)
	if _, err := b.api.UpdateSettings(context.Background(), localapi.Settings{ForwarderBind: &ip}); err != nil {
		b.t.Fatal(err)
	}
}

// needLoopback skips the test where the extra loopback address cannot be
// used (only Linux routes all of 127.0.0.0/8 to loopback by default).
func needLoopback(t *testing.T, ip string) {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skipf("loopback address %s is not usable here: %v", ip, err)
	}
	ln.Close()
}

func (b *testBox) onlyPartner() localapi.Partner {
	b.t.Helper()
	s := b.status()
	if len(s.Partners) != 1 {
		b.t.Fatalf("%d friends", len(s.Partners))
	}
	return s.Partners[0]
}

// call sends one HTTP request to a forwarder address.
func call(t *testing.T, fwd, method, path string, body []byte) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+fwd+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body == nil {
		req.Body = nil
	}
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s via %s: %v", method, path, fwd, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Status
}

func blob(seed string, n int) ([]byte, string) {
	b := bytes.Repeat([]byte(seed), n/len(seed)+1)[:n]
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

// TestStorageThroughForwarder: a box's forwarder reaches its partner's
// storage through the tunnel, into the right directory, with the
// partner's append-only policy and quota; the policy toggle works at
// runtime; nothing but 8000 and 8001 answers in the tunnel; the
// forwarder keeps its address across a restart, follows a bind change,
// reports a taken port, and fails fast when the tunnel is down.
//
// Not parallel: it shortens the package variable forwarderRetry, which
// every daemon reads. Serial tests run before the parallel ones start.
func TestStorageThroughForwarder(t *testing.T) {
	oldRetry := forwarderRetry
	forwarderRetry = 200 * time.Millisecond
	t.Cleanup(func() { forwarderRetry = oldRetry })

	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	// Alice offers Bob 1000 bytes; Bob offers Alice 8000, a little less
	// than two 4 KiB allocation units (storage.Charge).
	inv, err := a.api.CreateInvite(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 8000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)

	pa, pb := a.onlyPartner(), b.onlyPartner() // a's view of Bob, b's view of Alice
	if pa.Forwarder != a.bind+":8431" || pa.RepoURL != "rest:http://"+a.bind+":8431/" || pa.ForwarderError != "" {
		t.Fatalf("Alice's forwarder %q, URL %q, error %q", pa.Forwarder, pa.RepoURL, pa.ForwarderError)
	}
	if pb.StorageAppendOnly || pb.StorageUsedBytes != 0 || pb.QuotaOfferedBytes != 8000 || pb.StorageError != "" {
		t.Fatalf("Bob's storage for Alice: %+v", pb)
	}
	fwd := pa.Forwarder

	// Alice's requests land in <Bob's data>/repos/<Bob's pairing ID>/.
	if code, st := call(t, fwd, "POST", "/?create=true", nil); code != 200 {
		t.Fatalf("create: %s", st)
	}
	repoDir := filepath.Join(b.cfg.DataDir, ReposDir, pb.ID)
	if _, err := os.Stat(filepath.Join(repoDir, "keys")); err != nil {
		t.Fatalf("repository not created in Bob's directory for Alice: %v", err)
	}
	data, name := blob("alice", 1500)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "data", name[:2], name)); err != nil {
		t.Fatalf("blob not stored: %v", err)
	}
	if got := b.onlyPartner().StorageUsedBytes; got != storage.AllocUnit {
		t.Fatalf("Bob counts %d bytes for Alice, want one 4 KiB unit", got)
	}
	// Bob's quota for Alice is 8000 bytes: a second unit does not fit.
	more, name2 := blob("more", 600)
	if code, st := call(t, fwd, "POST", "/data/"+name2, more); code != http.StatusInsufficientStorage {
		t.Fatalf("save over the quota: %s", st)
	}
	// A delete moves the object into Bob's holding area (contracts
	// §21.4): no longer served, still counted; a config is never deleted.
	if code, st := call(t, fwd, "DELETE", "/data/"+name, nil); code != 200 {
		t.Fatalf("delete into the hold: %s", st)
	}
	if _, err := os.Stat(filepath.Join(repoDir, storage.HoldDir, "default", "data", name[:2], name)); err != nil {
		t.Fatalf("deleted object not held: %v", err)
	}
	if code, _ := call(t, fwd, "GET", "/data/"+name, nil); code != http.StatusNotFound {
		t.Fatalf("held object still served: %d", code)
	}
	if p := b.onlyPartner(); p.StorageUsedBytes != storage.AllocUnit || p.Hold.Here.HeldFiles != 1 {
		t.Fatalf("Bob after the delete: used %d, held %d", p.StorageUsedBytes, p.Hold.Here.HeldFiles)
	}
	if code, st := call(t, fwd, "DELETE", "/config", nil); code != http.StatusForbidden {
		t.Fatalf("delete of the config: %s", st)
	}

	// Inside the tunnel only storage and control answer.
	bobAddr := netip.MustParseAddr(pa.TunnelAddress)
	for _, port := range []uint16{storage.Port, 8001} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, err := a.d.tun.Net().DialContextTCPAddrPort(ctx, netip.AddrPortFrom(bobAddr, port))
		cancel()
		if err != nil {
			t.Fatalf("port %d in the tunnel: %v", port, err)
		}
		c.Close()
	}
	for _, port := range []uint16{22, 80, 7999, 8002, 8420, 8431, 41820} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, err := a.d.tun.Net().DialContextTCPAddrPort(ctx, netip.AddrPortFrom(bobAddr, port))
		timedOut := ctx.Err() != nil
		cancel()
		if err == nil {
			c.Close()
			t.Fatalf("port %d answers inside the tunnel", port)
		}
		if timedOut {
			t.Fatalf("port %d: no refusal, only a timeout", port)
		}
	}

	// A restart keeps the forwarder's address.
	a.stop()
	a.start()
	a.waitConnected(30 * time.Second)
	if p := a.onlyPartner(); p.Forwarder != fwd || p.RepoURL != pa.RepoURL {
		t.Fatalf("after a restart: %q %q", p.Forwarder, p.RepoURL)
	}
	waitFor(t, 10*time.Second, "the forwarder after the restart", func() bool {
		c, err := net.DialTimeout("tcp", fwd, time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	if code, st := call(t, fwd, "GET", "/keys/", nil); code != 200 {
		t.Fatalf("list after a restart: %s", st)
	}

	// A bind change moves the forwarder at once.
	newIP := testnet.Addr(t)
	a.setBind(newIP)
	newFwd := newIP + ":8431"
	if p := a.onlyPartner(); p.Forwarder != newFwd || p.RepoURL != "rest:http://"+newFwd+"/" {
		t.Fatalf("after the bind change: %q %q", p.Forwarder, p.RepoURL)
	}
	waitFor(t, 10*time.Second, "the forwarder on the new address", func() bool {
		c, err := net.DialTimeout("tcp", newFwd, time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	if c, err := net.DialTimeout("tcp", fwd, time.Second); err == nil {
		c.Close()
		t.Fatal("the old forwarder address still listens")
	}

	// A taken port is reported and retried.
	squatIP := testnet.Addr(t)
	squat, err := net.Listen("tcp", squatIP+":8431")
	if err != nil {
		t.Fatal(err)
	}
	a.setBind(squatIP)
	waitFor(t, 10*time.Second, "the forwarder error", func() bool { return a.onlyPartner().ForwarderError != "" })
	squat.Close()
	waitFor(t, 10*time.Second, "the forwarder after the port was freed", func() bool { return a.onlyPartner().ForwarderError == "" })
	fwd = squatIP + ":8431"
	if code, st := call(t, fwd, "GET", "/keys/", nil); code != 200 {
		t.Fatalf("list via the retried forwarder: %s", st)
	}
	evs, err := a.api.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs.Events {
		found = found || e.Kind == evForwarder
	}
	if !found {
		t.Fatal("no forwarder event")
	}

	// Tunnel down: the forwarder answers 503 at once.
	b.stop()
	a.d.upWindowNow.Store(int64(time.Second)) // the next handshake check sees it down
	waitFor(t, 15*time.Second, "Alice to see the tunnel down", func() bool {
		up, _ := a.d.managerFor(pa.ID).tunnelUp()
		return !up
	})
	start := time.Now()
	code, st := call(t, fwd, "HEAD", "/config", nil)
	if code != http.StatusServiceUnavailable || !strings.Contains(st, "tunnel to friend is down") {
		t.Fatalf("tunnel down: %s", st)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the refusal took %v", d)
	}
}

// TestRemovePairingStopsStorage: removing a pairing stops its forwarder,
// stops serving its repository, and removes the repository directory if
// the partner never stored anything.
func TestRemovePairingStopsStorage(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	pa := a.onlyPartner()
	dir := filepath.Join(a.cfg.DataDir, ReposDir, pa.ID)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("no repository directory for Bob: %v", err)
	}
	waitFor(t, 10*time.Second, "the forwarder", func() bool {
		c, err := net.DialTimeout("tcp", pa.Forwarder, time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	})

	if err := a.d.removePairing(pa.ID); err != nil {
		t.Fatal(err)
	}
	if a.d.storage.Repo(pa.ID) != nil {
		t.Fatal("repository still served")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the empty repository directory was kept")
	}
	if c, err := net.DialTimeout("tcp", pa.Forwarder, time.Second); err == nil {
		c.Close()
		t.Fatal("the forwarder still listens")
	}
}

// TestStorageEarlyAnswerReachesClient: an upload that does not fit is
// answered 507 before its body is read, and the storage service then
// closes the connection with the body unread, which resets it. The
// answer must still reach the client through the forwarder and the
// tunnel, for every body size and also when the client asked for
// "Connection: close" (net/http then closes at once, without its usual
// half-close and pause). Before the forwarder let the other direction
// drain after an error, about half of these lost the 507 to a reset.
func TestStorageEarlyAnswerReachesClient(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b) // Bob offers Alice 2000 bytes
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	fwd := a.onlyPartner().Forwarder

	post := func(n int, connClose bool) (int, error) {
		c, err := net.Dial("tcp", fwd)
		if err != nil {
			return 0, err
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(20 * time.Second))
		hdr := "POST /data/" + strings.Repeat("ab", 32) + " HTTP/1.1\r\nHost: bwf\r\nContent-Length: " + strconv.Itoa(n) + "\r\n"
		if connClose {
			hdr += "Connection: close\r\n"
		}
		if _, err := c.Write([]byte(hdr + "\r\n")); err != nil {
			return 0, err
		}
		// The body write may fail once the server has given up on it;
		// what matters is that the answer can be read.
		_, _ = c.Write(make([]byte, n))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	for round := 0; round < 3; round++ {
		for _, n := range []int{100_000, 300_000, 1_000_000, 2_000_001, 20_000_000} {
			for _, cc := range []bool{true, false} {
				code, err := post(n, cc)
				if err != nil || code != http.StatusInsufficientStorage {
					t.Errorf("POST of %d bytes (Connection: close %v): %d, %v; want 507", n, cc, code, err)
				}
			}
		}
	}
}

// TestStorageAddRetried: when a partner's repository cannot be served (here
// its directory is unreadable when bwfd starts), the reason is shown in
// the partner's status and recorded as an event, and bwfd keeps trying,
// so storage comes back once the problem is fixed without a restart
// (finding: the failure was logged once and storage stayed off until the
// next restart).
//
// Not parallel: it shortens the package variable storageRetryMin, which
// every daemon reads. Serial tests run before the parallel ones start.
func TestStorageAddRetried(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-0 directory")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no mode-0 directory (chmod sets only the read-only attribute)")
	}
	oldMin := storageRetryMin
	storageRetryMin = 200 * time.Millisecond
	t.Cleanup(func() { storageRetryMin = oldMin })

	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b) // Bob offers Alice 2000 bytes
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	pb := b.onlyPartner()
	repoDir := filepath.Join(b.cfg.DataDir, ReposDir, pb.ID)

	b.stop()
	if err := os.Chmod(repoDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(repoDir, 0o700) })
	b.start()
	waitFor(t, 10*time.Second, "the storage error in Bob's status", func() bool { return b.onlyPartner().StorageError != "" })
	t.Logf("storage error: %s", b.onlyPartner().StorageError)
	if b.d.storage.Repo(pb.ID) != nil {
		t.Fatal("the repository is registered although it could not be read")
	}
	evs, err := b.api.Events(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs.Events {
		found = found || e.Kind == evStorage
	}
	if !found {
		t.Fatal("no storage event")
	}

	// Fixed: served again, without a restart.
	if err := os.Chmod(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "storage to come back", func() bool {
		return b.onlyPartner().StorageError == "" && b.d.storage.Repo(pb.ID) != nil
	})
	a.waitConnected(30 * time.Second)
	fwd := a.onlyPartner().Forwarder
	waitFor(t, 20*time.Second, "Alice's requests to reach Bob's storage", func() bool {
		code, _ := call(t, fwd, "GET", "/keys/", nil)
		return code == 200 || code == 404
	})
}
