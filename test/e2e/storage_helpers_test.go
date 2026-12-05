package e2e

// Helpers for the M4 storage and forwarder tests (plan §16): finding
// restic, running it against a forwarder, generating and comparing file
// trees, pairing boxes, and speaking raw HTTP through a connection.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/localapi"
)

// findRestic returns the restic binary: $BWF_RESTIC, then PATH, then the
// copy the repository's .cache/restic directory holds. It skips the test,
// with the reason, when there is none.
func findRestic(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("BWF_RESTIC"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("BWF_RESTIC=%q: %v", p, err)
		}
		return p
	}
	if p, err := exec.LookPath("restic"); err == nil {
		return p
	}
	cached := filepath.Join("..", "..", ".cache", "restic", "restic")
	if _, err := os.Stat(cached); err == nil {
		abs, _ := filepath.Abs(cached)
		return abs
	}
	t.Skip("restic not found: set BWF_RESTIC, put restic on PATH, or place it at .cache/restic/restic (see test/e2e/storage_helpers_test.go)")
	return ""
}

// restic runs the restic binary against one repository URL.
type restic struct {
	t        *testing.T
	bin      string
	repo     string // rest:http://...
	password string
	cache    string
	home     string
}

func newRestic(t *testing.T, repoURL, password string) *restic {
	t.Helper()
	return &restic{t: t, bin: findRestic(t), repo: repoURL, password: password,
		cache: t.TempDir(), home: t.TempDir()}
}

// run runs restic with args and returns its combined output. It kills
// restic after limit (restic retries failed requests for minutes) and then
// returns context.DeadlineExceeded.
func (r *restic) run(limit time.Duration, args ...string) (string, error) {
	r.t.Helper()
	c, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(c, r.bin, append([]string{"-r", r.repo, "--cache-dir", r.cache}, args...)...)
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+r.password, "HOME="+r.home,
		"RESTIC_PROGRESS_FPS=0", "RESTIC_REPOSITORY=", "RESTIC_REPOSITORY_FILE=", "RESTIC_PASSWORD_FILE=")
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if c.Err() != nil {
		err = context.DeadlineExceeded
	}
	return out.String(), err
}

// must runs restic and fails the test if it fails.
func (r *restic) must(limit time.Duration, args ...string) string {
	r.t.Helper()
	out, err := r.run(limit, args...)
	if err != nil {
		r.t.Fatalf("restic %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// genTree writes a deterministic tree of about size bytes under root:
// nested directories, an executable, a 0600 file, an empty file, a symlink
// and (a quarter of the data) compressible text. Random data is
// incompressible, so the repository grows by about size.
func genTree(t *testing.T, root string, size int, seed int64) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	write := func(rel string, data []byte, mode os.FileMode) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil { // not subject to the umask
			t.Fatal(err)
		}
	}
	random := func(n int) []byte {
		b := make([]byte, n)
		rng.Read(b)
		return b
	}
	per := size / 12
	for i := 0; i < 8; i++ {
		write(fmt.Sprintf("docs/y%d/m%d/file%d.bin", i, i%3, i), random(per), 0o644)
	}
	write("photos/2024/big.raw", random(per*2), 0o644)
	write("bin/run.sh", []byte("#!/bin/sh\necho hello\n"), 0o755)
	write("secret/key.txt", random(4096), 0o600)
	write("empty.txt", nil, 0o644)
	write("notes/readme.txt", bytes.Repeat([]byte("backup with friends\n"), per/20/4), 0o644)
	write("a/b/c/d/e/deep.txt", []byte("deep\n"), 0o640)
	if err := os.Symlink("docs/y0/m0/file0.bin", filepath.Join(root, "link-to-file0")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("does-not-exist", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
}

// compareTrees fails the test unless dir b holds exactly what dir a holds:
// the same paths, types, permission bits, contents and symlink targets
// (directory times are not compared). It reports with t.Errorf only, so
// it may be called from any goroutine.
func compareTrees(t *testing.T, a, b string) {
	t.Helper()
	seen := map[string]bool{}
	err := filepath.WalkDir(a, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(a, p)
		seen[rel] = true
		pb := filepath.Join(b, rel)
		ia, err := os.Lstat(p)
		if err != nil {
			return err
		}
		ib, err := os.Lstat(pb)
		if err != nil {
			t.Errorf("restored tree misses %q: %v", rel, err)
			return nil
		}
		if ia.Mode().Type() != ib.Mode().Type() {
			t.Errorf("%q: type %v, restored %v", rel, ia.Mode().Type(), ib.Mode().Type())
			return nil
		}
		switch {
		case ia.Mode()&os.ModeSymlink != 0:
			ta, _ := os.Readlink(p)
			tb, _ := os.Readlink(pb)
			if ta != tb {
				t.Errorf("symlink %q -> %q, restored -> %q", rel, ta, tb)
			}
		case ia.Mode().IsRegular():
			if ia.Mode().Perm() != ib.Mode().Perm() {
				t.Errorf("%q: mode %v, restored %v", rel, ia.Mode().Perm(), ib.Mode().Perm())
			}
			ca, _ := os.ReadFile(p)
			cb, _ := os.ReadFile(pb)
			if !bytes.Equal(ca, cb) {
				t.Errorf("%q: content differs (%d vs %d bytes)", rel, len(ca), len(cb))
			}
		}
		return nil
	})
	if err != nil {
		t.Errorf("comparing %s with %s: %v", a, b, err)
		return
	}
	filepath.WalkDir(b, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(b, p)
		if err == nil && !seen[rel] {
			t.Errorf("restored tree has extra %q", rel)
		}
		return nil
	})
}

// restoreAndCompare restores the latest snapshot into a new directory and
// compares it with src. (restic stores absolute paths, so the tree lands
// at <target>/<src>.)
func (r *restic) restoreAndCompare(src string) {
	r.t.Helper()
	target := r.t.TempDir()
	r.must(2*time.Minute, "restore", "latest", "--target", target)
	compareTrees(r.t, src, filepath.Join(target, src))
}

// loopbackNet is this test process's own /24 inside 127.0.0.0/8:
// 127.<a>.<b>.0, chosen at random once per process (a in 100..254, so it
// never meets 127.0.0.x, the default forwarder bind, or 127.77.x, which
// the daemon's unit tests use).
//
// Every box of a test allocates its forwarder ports from 8431 (state
// FirstForwarderPort), and a box's port is fixed in its state before the
// forwarder binds it. With fixed addresses, two e2e runs on one host
// (two sessions, or "go test -count=2" next to another run) bound the
// same 127.0.0.<n>:8431: the second run's forwarder failed to listen,
// and its restic reached the first run's forwarder and so another run's
// partner ("config file already exists", 503, set directories that the
// test never created). A per-process /24 keeps the runs apart; Linux
// routes all of 127.0.0.0/8 to the loopback interface.
var loopbackNet = [2]int{100 + rand.Intn(155), rand.Intn(256)}

// loopbackAddr returns address n (2..254) of this process's loopback /24.
func loopbackAddr(n int) string {
	return fmt.Sprintf("127.%d.%d.%d", loopbackNet[0], loopbackNet[1], n)
}

// startStorageBox starts a box whose forwarder binds its own loopback
// address loopbackAddr(n), because every box of a test runs on one host
// and each allocates forwarder ports from 8431.
func (w *world) startStorageBox(name string, n int) *box {
	w.t.Helper()
	b := w.startBox(name, func(c *daemon.Config) {
		tm := daemon.FastTiming()
		c.Timing = &tm
	})
	bind := loopbackAddr(n)
	if _, err := b.api.UpdateSettings(ctx(w.t), localapi.Settings{ForwarderBind: &bind}); err != nil {
		w.t.Fatal(err)
	}
	b.setManualEndpoint()
	return b
}

// partner returns the box's partner with the given display name.
func (b *box) partner(name string) localapi.Partner {
	b.w.t.Helper()
	for _, p := range b.status().Partners {
		if p.DisplayName == name {
			return p
		}
	}
	b.w.t.Fatalf("%s has no partner %q", b.name, name)
	return localapi.Partner{}
}

// waitPartner polls until the named partner is connected.
func (b *box) waitPartner(name string, budget time.Duration, since time.Time) localapi.Partner {
	b.w.t.Helper()
	deadline := time.Now().Add(budget)
	var p localapi.Partner
	for time.Now().Before(deadline) {
		for _, q := range b.status().Partners {
			if q.DisplayName == name {
				p = q
			}
		}
		if p.Connection == localapi.Connected && p.LastHandshakeAt.After(since) {
			return p
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.w.t.Fatalf("%s: partner %q not connected within %v: %+v", b.name, name, budget, p)
	return p
}

// pair pairs two boxes through the real flow. inviter offers
// offeredByInviter bytes of storage to accepter, which offers
// offeredByAccepter back. It returns each side's partner record.
func (w *world) pair(inviter, accepter *box, offeredByInviter, offeredByAccepter uint64) (pi, pa localapi.Partner) {
	w.t.Helper()
	start := time.Now()
	inv, err := inviter.api.CreateInvite(ctx(w.t), offeredByInviter)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := accepter.api.Accept(ctx(w.t), inv.Invite, offeredByAccepter); err != nil {
		w.t.Fatal(err)
	}
	if ii := inviter.waitInvite(inv.ID, 15*time.Second); ii.State != localapi.InvitePaired {
		w.t.Fatalf("%s's invite = %+v", inviter.name, ii)
	}
	pi = inviter.waitPartner(accepter.name, 60*time.Second, start)
	pa = accepter.waitPartner(inviter.name, 60*time.Second, start)
	return pi, pa
}

// repoDir is where a box keeps the repository of one pairing (plan §8.1).
func (b *box) repoDir(pairingID string) string {
	return filepath.Join(b.dataDir, "repos", pairingID)
}

// dirSize is the number of bytes of regular files under dir.
func dirSize(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// dialFunc opens a TCP connection to address (host:port).
type dialFunc func(ctx context.Context, address string) (net.Conn, error)

// netDial is the dialFunc for plain TCP on the host (a forwarder).
func netDial(c context.Context, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(c, "tcp", address)
}

// rawResp is the answer to rawHTTP.
type rawResp struct {
	Status int
	Body   string
}

// rawHTTP sends one request, with exactly the path given (no client
// normalisation, so that "/../x" reaches the server as written), over a
// fresh connection and reads the answer. A connection that is refused,
// closed or silent for limit gives an error. The body is written while
// the answer is read, as an HTTP client does: a server may answer (507,
// say) before it has read the body and then close the connection, and
// that answer counts, not the failed rest of the write.
func rawHTTP(dial dialFunc, address, method, path string, body []byte, limit time.Duration) (rawResp, error) {
	c, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	conn, err := dial(c, address)
	if err != nil {
		return rawResp{}, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(limit))
	req := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: bwf\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", method, path, len(body))
	wrote := make(chan error, 1)
	go func() {
		_, err := conn.Write(append([]byte(req), body...))
		wrote <- err
	}()
	rd := bufio.NewReader(conn)
	resp, err := http.ReadResponse(rd, nil)
	if err != nil {
		conn.Close() // ends the write too
		if werr := <-wrote; werr != nil {
			return rawResp{}, fmt.Errorf("%w (writing the request: %v)", err, werr)
		}
		return rawResp{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return rawResp{Status: resp.StatusCode}, err
	}
	return rawResp{Status: resp.StatusCode, Body: string(b)}, nil
}

// itoa is strconv.Itoa, short for table-style code.
func itoa(n int) string { return strconv.Itoa(n) }
