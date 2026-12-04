package storage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two partners' tunnel addresses (any fd00::/8 addresses will do: the
// service only compares them).
var (
	addrA = netip.MustParseAddr("fd11:1111:1111:1111:1111:1111:1111:1111")
	addrB = netip.MustParseAddr("fd22:2222:2222:2222:2222:2222:2222:2222")
	addrX = netip.MustParseAddr("fd33:3333:3333:3333:3333:3333:3333:3333") // not a partner
)

const (
	idA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	idB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func newService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repos")
	s, err := New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func mustAdd(t *testing.T, s *Service, id string, a netip.Addr, p Policy) *Repo {
	t.Helper()
	r, err := s.Add(context.Background(), id, a, p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// do sends one request to the service as if it came from src. A nil body
// means no body; length -1 means "no Content-Length".
func do(t *testing.T, s http.Handler, src netip.Addr, method, path string, body []byte, length int64) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = netip.AddrPortFrom(src, 40000).String()
	if length != 0 {
		req.ContentLength = length
	}
	if req.ContentLength >= 0 && body != nil {
		// As a real server request has it (rest-server reads the header).
		req.Header.Set("Content-Length", fmt.Sprint(req.ContentLength))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

// object returns a blob and its name (restic names objects by their
// SHA-256, which rest-server checks).
func object(seed string, size int) ([]byte, string) {
	b := bytes.Repeat([]byte(seed), size/len(seed)+1)[:size]
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

// initRepo creates the repository layout, as "restic init" does first.
func initRepo(t *testing.T, s http.Handler, src netip.Addr) {
	t.Helper()
	if w := do(t, s, src, "POST", "/?create=true", nil, 0); w.Code != 200 {
		t.Fatalf("create repository: %d %s", w.Code, w.Body)
	}
}

func list(t *testing.T, s http.Handler, src netip.Addr, typ string) []string {
	t.Helper()
	w := do(t, s, src, "GET", "/"+typ+"/", nil, 0)
	if w.Code != 200 {
		t.Fatalf("list %s: %d", typ, w.Code)
	}
	var names []string
	if err := json.Unmarshal(w.Body.Bytes(), &names); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestRoutingBySource(t *testing.T) {
	s, dir := newService(t)
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	initRepo(t, s, addrA)
	initRepo(t, s, addrB)

	blob, name := object("partner A's data", 1000)
	if w := do(t, s, addrA, "POST", "/data/"+name, blob, 0); w.Code != 200 {
		t.Fatalf("A saves a blob: %d %s", w.Code, w.Body)
	}
	if w := do(t, s, addrA, "POST", "/config", []byte("config of A"), 0); w.Code != 200 {
		t.Fatalf("A saves its config: %d %s", w.Code, w.Body)
	}

	// The blob is in A's directory and nowhere else.
	if _, err := os.Stat(filepath.Join(dir, idA, "data", name[:2], name)); err != nil {
		t.Fatalf("blob not in A's repository: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, idB, "data", name[:2], name)); err == nil {
		t.Fatal("A's blob landed in B's repository")
	}

	// A sees its own objects; B, asking for the same paths, does not.
	if got := list(t, s, addrA, "data"); !slices.Equal(got, []string{name}) {
		t.Fatalf("A lists %v", got)
	}
	if got := list(t, s, addrB, "data"); len(got) != 0 {
		t.Fatalf("B lists A's data: %v", got)
	}
	if w := do(t, s, addrB, "GET", "/data/"+name, nil, 0); w.Code != 404 {
		t.Fatalf("B reads A's blob: %d", w.Code)
	}
	if w := do(t, s, addrB, "GET", "/config", nil, 0); w.Code != 404 {
		t.Fatalf("B reads A's config: %d %q", w.Code, w.Body)
	}
	if w := do(t, s, addrA, "GET", "/config", nil, 0); w.Code != 200 || w.Body.String() != "config of A" {
		t.Fatalf("A reads its config: %d %q", w.Code, w.Body)
	}

	// The path cannot choose the directory: traversal attempts stay
	// inside the caller's repository (rest-server matches the path
	// exactly, so they are simply not found).
	for _, p := range []string{"/../" + idA + "/config", "/%2e%2e/" + idA + "/config", "/data/../../" + idA + "/config", "/" + idA + "/config"} {
		if w := do(t, s, addrB, "GET", p, nil, 0); w.Code == 200 {
			t.Fatalf("B reads %s: %d %q", p, w.Code, w.Body)
		}
	}

	// IPv4-mapped forms of nothing in particular are unmapped; a mapped
	// form of a v6 address does not exist, so check a v4 partner.
	v4 := netip.MustParseAddr("192.0.2.1")
	const idC = "cccccccccccccccccccccccccccccccc"
	mustAdd(t, s, idC, netip.AddrFrom16(v4.As16()), Policy{QuotaBytes: 1 << 20})
	if w := do(t, s, v4, "POST", "/?create=true", nil, 0); w.Code != 200 {
		t.Fatalf("v4 partner, routed by its unmapped address: %d", w.Code)
	}
}

func TestUnknownSourceRefused(t *testing.T) {
	s, dir := newService(t)
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	before := dirTree(t, dir)

	blob, name := object("x", 100)
	for _, c := range []struct{ method, path string }{
		{"POST", "/?create=true"},
		{"POST", "/data/" + name},
		{"GET", "/config"},
		{"GET", "/data/"},
		{"DELETE", "/data/" + name},
	} {
		var body []byte
		if c.method == "POST" {
			body = blob
		}
		w := do(t, s, addrX, c.method, c.path, body, 0)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "not a partner") {
			t.Errorf("%s %s from a stranger: %d %q", c.method, c.path, w.Code, w.Body)
		}
	}
	// A remote address that does not parse is a stranger too.
	req := httptest.NewRequest("GET", "/config", nil)
	req.RemoteAddr = "garbage"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("unparsable source: %d", w.Code)
	}
	if after := dirTree(t, dir); !slices.Equal(before, after) {
		t.Fatalf("a stranger's requests changed the disk:\nbefore %v\nafter  %v", before, after)
	}
}

// dirTree lists every path under dir.
func dirTree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
		return nil
	})
	return out
}

func TestAppendOnlyAndToggle(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	initRepo(t, s, addrA)

	save := func(typ, seed string) string {
		b, n := object(seed, 300)
		if w := do(t, s, addrA, "POST", "/"+typ+"/"+n, b, 0); w.Code != 200 {
			t.Fatalf("save %s: %d", typ, w.Code)
		}
		return n
	}
	data := save("data", "d")
	snap := save("snapshots", "s")
	lock := save("locks", "l")
	if w := do(t, s, addrA, "POST", "/config", []byte("cfg"), 0); w.Code != 200 {
		t.Fatal(w.Code)
	}

	// Append-only: deletes are refused, except locks.
	for _, p := range []string{"/data/" + data, "/snapshots/" + snap, "/config"} {
		if w := do(t, s, addrA, "DELETE", p, nil, 0); w.Code != http.StatusForbidden {
			t.Errorf("DELETE %s while append-only: %d", p, w.Code)
		}
	}
	if w := do(t, s, addrA, "DELETE", "/locks/"+lock, nil, 0); w.Code != 200 {
		t.Errorf("DELETE of a lock while append-only: %d", w.Code)
	}
	if got := list(t, s, addrA, "snapshots"); len(got) != 1 {
		t.Fatalf("snapshot gone: %v", got)
	}
	used := r.UsedBytes()

	// Lift it (the prune window, M7): deletes work, without a restart,
	// and the accounting follows.
	r.SetAppendOnly(false)
	if r.Policy().AppendOnly {
		t.Fatal("policy not changed")
	}
	if w := do(t, s, addrA, "DELETE", "/snapshots/"+snap, nil, 0); w.Code != 200 {
		t.Fatalf("DELETE of a snapshot with append-only lifted: %d", w.Code)
	}
	if got := list(t, s, addrA, "snapshots"); len(got) != 0 {
		t.Fatalf("snapshot still there: %v", got)
	}
	// Every file is charged whole 4 KiB units (Charge).
	if r.UsedBytes() != used-AllocUnit {
		t.Fatalf("used %d after deleting a 300-byte file (one unit) of %d bytes", r.UsedBytes(), used)
	}
	if w := do(t, s, addrA, "DELETE", "/config", nil, 0); w.Code != 200 {
		t.Fatalf("DELETE of the config with append-only lifted: %d", w.Code)
	}
	if r.UsedBytes() != used-2*AllocUnit {
		t.Fatalf("used %d after deleting the 3-byte config", r.UsedBytes())
	}
	if w := do(t, s, addrA, "POST", "/config", []byte("cfg"), 0); w.Code != 200 {
		t.Fatal(w.Code)
	}

	// And back on.
	r.SetAppendOnly(true)
	if w := do(t, s, addrA, "DELETE", "/data/"+data, nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("DELETE after append-only came back: %d", w.Code)
	}
}

// TestPolicySwapOnOpenConnection checks that a policy change applies to
// the next request on a keep-alive connection that is already open.
func TestPolicySwapOnOpenConnection(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, netip.MustParseAddr("127.0.0.1"), Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	base := "http://" + ln.Addr().String()
	client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1}}
	defer client.CloseIdleConnections()

	call := func(method, path string, body []byte) int {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, _ := http.NewRequest(method, base+path, rd)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := call("POST", "/?create=true", nil); c != 200 {
		t.Fatal(c)
	}
	b, n := object("k", 100)
	if c := call("POST", "/keys/"+n, b); c != 200 {
		t.Fatal(c)
	}
	if c := call("DELETE", "/keys/"+n, nil); c != 403 {
		t.Fatalf("delete while append-only: %d", c)
	}
	r.SetAppendOnly(false)
	if c := call("DELETE", "/keys/"+n, nil); c != 200 {
		t.Fatalf("delete after the policy change, same connection: %d", c)
	}
}

func TestQuota(t *testing.T) {
	s, dir := newService(t)
	const unit = AllocUnit
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 5 * unit})
	initRepo(t, s, addrA)

	// Files are charged in whole 4 KiB units: 9000 bytes are 3 units.
	b1, n1 := object("first", 9000)
	if w := do(t, s, addrA, "POST", "/data/"+n1, b1, 0); w.Code != 200 {
		t.Fatalf("first blob: %d", w.Code)
	}
	if got := r.UsedBytes(); got != 3*unit {
		t.Fatalf("used %d, want %d", got, 3*unit)
	}
	// 3 + 3 units > 5: refused before anything is written, with the
	// status restic reports as a full repository.
	b2, n2 := object("second", 9000)
	if w := do(t, s, addrA, "POST", "/data/"+n2, b2, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("blob over the quota: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(dir, idA, "data", n2[:2], n2)); err == nil {
		t.Fatal("the refused blob was stored")
	}
	if got := r.UsedBytes(); got != 3*unit {
		t.Fatalf("used %d after a refused blob, want %d", got, 3*unit)
	}
	// What still fits is accepted: 4097 bytes are 2 units, which fills
	// the quota exactly.
	b3, n3 := object("third", unit+1)
	if w := do(t, s, addrA, "POST", "/index/"+n3, b3, 0); w.Code != 200 {
		t.Fatalf("blob that fits: %d", w.Code)
	}
	// Now even the smallest file is refused: a 1-byte object and a 5-byte
	// config each cost a whole unit.
	b4, n4 := object("x", 1)
	if w := do(t, s, addrA, "POST", "/keys/"+n4, b4, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("1-byte object in a full repository: %d", w.Code)
	}
	if w := do(t, s, addrA, "POST", "/config", []byte("small"), 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("config in a full repository: %d", w.Code)
	}
	if got := r.UsedBytes(); got != 5*unit {
		t.Fatalf("used %d, want %d", got, 5*unit)
	}

	// The config counts too.
	rB := mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 2 * unit})
	initRepo(t, s, addrB)
	if w := do(t, s, addrB, "POST", "/config", []byte("small"), 0); w.Code != 200 {
		t.Fatalf("small config: %d", w.Code)
	}
	if got := rB.UsedBytes(); got != unit {
		t.Fatalf("used %d after the config, want %d", got, unit)
	}
	b5, n5 := object("fifth", unit)
	if w := do(t, s, addrB, "POST", "/keys/"+n5, b5, 0); w.Code != 200 {
		t.Fatalf("a unit after the config: %d", w.Code)
	}
	if w := do(t, s, addrB, "POST", "/keys/"+n4, b4, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("1-byte object over the quota: %d", w.Code)
	}

	// Uploads must declare their size.
	b6, n6 := object("sixth", 10)
	if w := do(t, s, addrA, "POST", "/keys/"+n6, b6, -1); w.Code != http.StatusLengthRequired {
		t.Fatalf("upload without Content-Length: %d", w.Code)
	}
}

func TestQuotaZeroStoresNothing(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 0})
	initRepo(t, s, addrA) // directories only
	b, n := object("k", 10)
	if w := do(t, s, addrA, "POST", "/keys/"+n, b, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("blob with quota 0: %d", w.Code)
	}
	if w := do(t, s, addrA, "POST", "/config", []byte("c"), 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("config with quota 0: %d", w.Code)
	}
	if r.UsedBytes() != 0 {
		t.Fatal(r.UsedBytes())
	}
}

func TestConfigLimits(t *testing.T) {
	s, _ := newService(t)
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 30})
	initRepo(t, s, addrA)
	if w := do(t, s, addrA, "POST", "/config", make([]byte, MaxConfigSize+1), 0); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("huge config: %d", w.Code)
	}
	if w := do(t, s, addrA, "POST", "/config", []byte("c"), -1); w.Code != http.StatusLengthRequired {
		t.Fatalf("config without Content-Length: %d", w.Code)
	}
}

func TestAccountingAndRescan(t *testing.T) {
	s, dir := newService(t)
	repoDir := filepath.Join(dir, idA)
	// Something is already there at start (from an earlier run): Add
	// measures it, counting regular files only.
	if err := os.MkdirAll(filepath.Join(repoDir, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "snapshots", "old"), make([]byte, 333), 0o600); err != nil {
		t.Fatal(err)
	}
	// An upload interrupted by a stop of bwfd left its temporary file:
	// Add deletes it, so it does not count.
	stale := filepath.Join(repoDir, "snapshots", strings.Repeat("ab", 32)+".rest-server-temp123456")
	if err := os.WriteFile(stale, make([]byte, 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	// One 333-byte file: one 4 KiB unit.
	if got := r.UsedBytes(); got != AllocUnit {
		t.Fatalf("used at start %d, want %d (one unit; directories and stale uploads are not counted)", got, AllocUnit)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("the interrupted upload's temporary file was kept")
	}
	initRepo(t, s, addrA)
	if got := r.UsedBytes(); got != AllocUnit {
		t.Fatalf("used after init %d, want %d", got, AllocUnit)
	}

	b, n := object("data", 4096)
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got := r.UsedBytes(); got != 2*AllocUnit {
		t.Fatalf("used %d after a write", got)
	}
	// A failed upload (content does not match its name) is not counted
	// and leaves no file.
	bad, _ := object("bad", 500)
	_, wrongName := object("other", 500)
	if w := do(t, s, addrA, "POST", "/data/"+wrongName, bad, 0); w.Code != http.StatusBadRequest {
		t.Fatalf("mismatched upload: %d", w.Code)
	}
	if got := r.UsedBytes(); got != 2*AllocUnit {
		t.Fatalf("used %d after a failed write", got)
	}

	// Drift: files change behind the service's back. The running count
	// does not notice; a rescan corrects it, both ways.
	if err := os.WriteFile(filepath.Join(repoDir, "index", "sneaky"), make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := r.UsedBytes(); got != 2*AllocUnit {
		t.Fatalf("used %d before the rescan", got)
	}
	if failed := s.RescanAll(); len(failed) != 0 {
		t.Fatalf("rescan failed for %v", failed)
	}
	if got := r.UsedBytes(); got != 3*AllocUnit {
		t.Fatalf("used %d after the rescan, want %d", got, 3*AllocUnit)
	}
	if err := os.Remove(filepath.Join(repoDir, "snapshots", "old")); err != nil {
		t.Fatal(err)
	}
	if err := r.Rescan(); err != nil {
		t.Fatal(err)
	}
	if got := r.UsedBytes(); got != 2*AllocUnit {
		t.Fatalf("used %d after a file vanished, want %d", got, 2*AllocUnit)
	}
	// The corrected count is what the quota uses.
	r2 := mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 3 * AllocUnit})
	if err := os.WriteFile(filepath.Join(r2.Dir(), "junk"), make([]byte, 2*AllocUnit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	r2.Rescan()
	initRepo(t, s, addrB)
	b5, n5 := object("x", 20)
	if w := do(t, s, addrB, "POST", "/keys/"+n5, b5, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("write over a quota filled behind our back: %d", w.Code)
	}
}

func TestAddRemove(t *testing.T) {
	s, dir := newService(t)
	for _, bad := range []string{"", "../etc", strings.Repeat("A", 32), strings.Repeat("a", 31), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/a"} {
		if _, err := s.Add(context.Background(), bad, addrA, Policy{}); err == nil {
			t.Errorf("Add(%q) accepted", bad)
		}
	}
	if _, err := s.Add(context.Background(), idA, netip.Addr{}, Policy{}); err == nil {
		t.Error("Add with no address accepted")
	}
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 10})
	if fi, err := os.Stat(filepath.Join(dir, idA)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("repository directory: %v %v", fi, err)
	}
	if _, err := s.Add(context.Background(), idA, addrB, Policy{}); err == nil {
		t.Error("same ID twice accepted")
	}
	if _, err := s.Add(context.Background(), idB, addrA, Policy{}); err == nil {
		t.Error("same source twice accepted")
	}
	if err := s.RemoveDirIfEmpty(idA); err == nil {
		t.Error("RemoveDirIfEmpty of a registered repository accepted")
	}

	s.Remove(idA)
	if s.Repo(idA) != nil {
		t.Fatal("still registered")
	}
	if w := do(t, s, addrA, "GET", "/config", nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("removed partner: %d", w.Code)
	}
	// The same source can be registered again under another ID (a
	// crossed invite replaces a pairing with the same box).
	mustAdd(t, s, idB, addrA, Policy{})
	s.Remove(idB)

	// An empty directory goes, one with contents stays.
	if err := s.RemoveDirIfEmpty(idA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, idA)); err == nil {
		t.Fatal("empty directory kept")
	}
	os.WriteFile(filepath.Join(dir, idB, "config"), []byte("x"), 0o600)
	if err := s.RemoveDirIfEmpty(idB); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, idB, "config")); err != nil {
		t.Fatal("non-empty directory removed")
	}
	if err := s.RemoveDirIfEmpty("cccccccccccccccccccccccccccccccc"); err != nil {
		t.Fatalf("missing directory: %v", err)
	}
}

// TestServeRefusesStrangersAtAccept uses a real listener: the source is
// 127.0.0.1, which is a partner or not depending on the registration.
func TestServeRefusesStrangersAtAccept(t *testing.T) {
	s, dir := newService(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	addr := ln.Addr().String()

	// Not a partner: closed before anything is read; no answer at all.
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "POST /?create=true HTTP/1.1\r\nHost: x\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := c.Read(make([]byte, 100)); err == nil || n > 0 {
		t.Fatalf("a stranger got an answer: %d bytes, %v", n, err)
	}
	c.Close()
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a stranger's connection touched the disk: %v", entries)
	}

	// A partner is served; Remove closes its open connection.
	mustAdd(t, s, idA, netip.MustParseAddr("127.0.0.1"), Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	c, err = net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /?create=true HTTP/1.1\r\nHost: x\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 12)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "HTTP/1.1 200" {
		t.Fatalf("partner: %q %v", buf, err)
	}
	s.Remove(idA)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, err := c.Read(make([]byte, 4096))
		if err == nil {
			continue // the rest of the 200 answer
		}
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("the removed partner's connection stayed open")
		}
		break
	}

	// The per-partner connection limit.
	mustAdd(t, s, idB, netip.MustParseAddr("127.0.0.1"), Policy{QuotaBytes: 1})
	var conns []net.Conn
	for range MaxConnsPerRepo {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		// One request each, so the server has accepted it.
		fmt.Fprintf(c, "GET /keys/ HTTP/1.1\r\nHost: x\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 4096)); err != nil {
			t.Fatalf("connection %d: %v", len(conns), err)
		}
	}
	extra, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(extra, "GET /keys/ HTTP/1.1\r\nHost: x\r\n\r\n")
	extra.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := extra.Read(make([]byte, 100)); err == nil || n > 0 {
		t.Fatalf("connection over the limit answered: %d, %v", n, err)
	}
	extra.Close()
	for _, c := range conns {
		c.Close()
	}

	s.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after Close")
	}
}

// TestEarlyAnswerHalfCloses: an upload over the quota is answered 507
// without its body being read. net/http then half-closes the connection
// and waits a moment before closing it (which resets it, the body being
// unread), so that the client gets the answer and an end of stream rather
// than a reset. That needs the tracked connection to pass CloseWrite on:
// without it the client sees nothing after the answer until the reset.
func TestEarlyAnswerHalfCloses(t *testing.T) {
	s, _ := newService(t)
	mustAdd(t, s, idA, netip.MustParseAddr("127.0.0.1"), Policy{AppendOnly: true, QuotaBytes: 1000})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)

	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const n = 600_000 // more than net/http discards on its own (256 KiB)
	fmt.Fprintf(c, "POST /data/%s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n", strings.Repeat("ab", 32), n)
	go c.Write(make([]byte, n)) // may block or fail once the server gives up
	rd := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(rd, nil)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("status %d, want 507", resp.StatusCode)
	}
	// The end of stream must come well before net/http's 500 ms pause
	// ends in a reset.
	c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := rd.ReadByte(); err != io.EOF {
		t.Fatalf("after the answer: %v, want end of stream (half-close)", err)
	}
}
