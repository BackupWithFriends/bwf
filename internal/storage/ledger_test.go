package storage

// Regression tests for the M4 review findings on accounting and quota:
// tiny files, racing config deletes, rescans racing uploads and deletes,
// concurrent uploads near the quota, interrupted config uploads, and
// stalled upload bodies.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChargeAndMaxFiles(t *testing.T) {
	for _, tc := range []struct{ size, want int64 }{
		{0, 4096}, {1, 4096}, {3, 4096}, {4096, 4096}, {4097, 8192},
		{16 << 20, 16 << 20}, {16<<20 + 1, 16<<20 + 4096}, {1 << 63 / 2, maxQuota},
	} {
		if got := Charge(tc.size); got != tc.want {
			t.Errorf("Charge(%d) = %d, want %d", tc.size, got, tc.want)
		}
	}
	for _, tc := range []struct {
		quota uint64
		want  int64
	}{
		{0, minFileAllowance}, {1 << 30, minFileAllowance},
		{1 << 40, 1 << 40 / fileAllowanceBytes}, {1 << 63, maxQuota / fileAllowanceBytes},
	} {
		if got := MaxFiles(tc.quota); got != tc.want {
			t.Errorf("MaxFiles(%d) = %d, want %d", tc.quota, got, tc.want)
		}
	}
}

// TestTinyFilesCharged: a partner cannot store more files than its quota
// holds 4 KiB units, however small they are (finding: 20 000 3-byte
// objects in a 64 KiB quota took 80 MB of disk).
func TestTinyFilesCharged(t *testing.T) {
	s, dir := newService(t)
	const quota = 64 << 10
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: quota})
	initRepo(t, s, addrA)
	accepted := 0
	for i := range 100 {
		b, n := object(fmt.Sprintf("%03d", i), 3)
		w := do(t, s, addrA, "POST", "/snapshots/"+n, b, 0)
		switch w.Code {
		case 200:
			accepted++
		case http.StatusInsufficientStorage:
		default:
			t.Fatalf("upload %d: %d", i, w.Code)
		}
	}
	if accepted != quota/AllocUnit {
		t.Fatalf("%d 3-byte files accepted in a %d-byte quota, want %d", accepted, quota, quota/AllocUnit)
	}
	if r.UsedBytes() != quota {
		t.Fatalf("used %d, want %d", r.UsedBytes(), quota)
	}
	// A rescan agrees with the running count.
	if err := r.Rescan(); err != nil || r.UsedBytes() != quota {
		t.Fatalf("after a rescan: used %d, %v", r.UsedBytes(), err)
	}
	if used, files, _ := scan(context.Background(), filepath.Join(dir, idA), false); used != quota || files != quota/AllocUnit {
		t.Fatalf("on disk: %d bytes charged in %d files", used, files)
	}
}

// TestFileAllowance: the file allowance refuses a file beyond it with
// 507, even when bytes are left.
func TestFileAllowance(t *testing.T) {
	var l ledger
	l.init(1<<40, areaCount{total: count{files: MaxFiles(1<<40) - 1}})
	if !l.reserve(AllocUnit) {
		t.Fatal("the last allowed file was refused")
	}
	l.commit(DefaultRepoID, AllocUnit)
	l.release(AllocUnit)
	if l.reserve(AllocUnit) {
		t.Fatal("a file beyond the allowance was accepted")
	}
	// A file in progress counts towards the allowance too.
	l.init(1<<40, areaCount{total: count{files: MaxFiles(1<<40) - 1}})
	if !l.reserve(AllocUnit) || l.reserve(AllocUnit) {
		t.Fatal("two reservations for the last allowed file")
	}

	// Through the service: a repository that already holds its allowance.
	s, dir := newService(t)
	repoDir := filepath.Join(dir, idA)
	if err := os.MkdirAll(filepath.Join(repoDir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 30})
	r.ledger.init(1<<30, areaCount{total: count{files: minFileAllowance}}) // as if it held 100 000 files
	b, n := object("k", 10)
	if w := do(t, s, addrA, "POST", "/keys/"+n, b, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("upload beyond the file allowance: %d", w.Code)
	}
}

// TestConfigDeleteRace: concurrent deletes of the config subtract it once
// (finding: each DELETE that saw the file subtracted its size, so the
// count went negative and the quota grew without limit).
func TestConfigDeleteRace(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: false, QuotaBytes: 1 << 20})
	initRepo(t, s, addrA)
	cfg := bytes.Repeat([]byte("c"), MaxConfigSize)
	for round := range 30 {
		if w := do(t, s, addrA, "POST", "/config", cfg, 0); w.Code != 200 {
			t.Fatalf("round %d: POST /config: %d", round, w.Code)
		}
		var wg sync.WaitGroup
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if w := do(t, s, addrA, "DELETE", "/config", nil, 0); w.Code != 200 {
					t.Errorf("DELETE /config: %d", w.Code)
				}
			}()
		}
		wg.Wait()
		if used, files := r.ledger.usage(); used != 0 || files != 0 {
			t.Fatalf("round %d: after the deletes, used %d in %d files, want 0", round, used, files)
		}
	}
}

// startedBody is an upload body that says when it is first read and then
// waits for release before it yields its data.
type startedBody struct {
	data    *bytes.Reader
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (b *startedBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return b.data.Read(p)
}

// TestConcurrentUploadsNearQuota: uploads that together do not fit get
// either 200 or a clean 507, never a 500 half-way, and the ones accepted
// fill the quota exactly (finding: 22 of 32 got 500 and half the quota
// stayed unused).
func TestConcurrentUploadsNearQuota(t *testing.T) {
	s, dir := newService(t)
	const quota = 16 * AllocUnit
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: quota})
	initRepo(t, s, addrA)

	release := make(chan struct{})
	const uploads = 32
	codes := make(chan int, uploads)
	var started sync.WaitGroup
	var wg sync.WaitGroup
	for i := range uploads {
		blob, name := object(fmt.Sprintf("upload %d", i), 2*AllocUnit)
		body := &startedBody{data: bytes.NewReader(blob), started: make(chan struct{}), release: release}
		req := httptest.NewRequest("POST", "/data/"+name, body)
		req.ContentLength = int64(len(blob))
		req.Header.Set("Content-Length", fmt.Sprint(len(blob)))
		req.RemoteAddr = netip.AddrPortFrom(addrA, 40000).String()
		started.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				select {
				case <-body.started:
				case <-done:
				}
				started.Done()
			}()
			s.ServeHTTP(w, req)
			close(done)
			codes <- w.Code
		}()
	}
	// Every upload has either been refused or is reading its body (its
	// reservation held); now let the bodies through.
	started.Wait()
	close(release)
	wg.Wait()
	close(codes)
	count := map[int]int{}
	for c := range codes {
		count[c]++
	}
	if len(count) > 2 || count[200] != quota/(2*AllocUnit) || count[507] != uploads-quota/(2*AllocUnit) {
		t.Fatalf("statuses %v, want %d x 200 and the rest 507", count, quota/(2*AllocUnit))
	}
	if r.UsedBytes() != quota {
		t.Fatalf("used %d, want the whole quota %d", r.UsedBytes(), quota)
	}
	if used, _, _ := scan(context.Background(), filepath.Join(dir, idA), false); used != quota {
		t.Fatalf("on disk %d, want %d", used, quota)
	}
	if r.ledger.resBytes != 0 || r.ledger.resFiles != 0 {
		t.Fatalf("reservations left: %d bytes, %d files", r.ledger.resBytes, r.ledger.resFiles)
	}
}

// failingBody yields some bytes, then fails as net/http's body does when
// the client goes away before Content-Length bytes arrived.
type failingBody struct{ data []byte }

func (b *failingBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

// TestInterruptedConfigUpload: a config upload cut off half-way leaves
// nothing behind, so the partner can upload it again even while
// append-only (finding: rest-server kept the truncated file, and an
// append-only partner could neither replace nor delete it).
func TestInterruptedConfigUpload(t *testing.T) {
	s, dir := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	initRepo(t, s, addrA)
	req := httptest.NewRequest("POST", "/config", &failingBody{data: []byte("partial")})
	req.ContentLength = 300
	req.Header.Set("Content-Length", "300")
	req.RemoteAddr = netip.AddrPortFrom(addrA, 40000).String()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("interrupted POST /config: %d, want 400", w.Code)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, idA))
	for _, e := range entries {
		if !e.IsDir() {
			t.Fatalf("an interrupted config upload left %s", e.Name())
		}
	}
	if r.UsedBytes() != 0 {
		t.Fatalf("used %d after an interrupted upload", r.UsedBytes())
	}
	cfg := []byte("the whole config")
	if w := do(t, s, addrA, "POST", "/config", cfg, 0); w.Code != 200 {
		t.Fatalf("retried POST /config: %d", w.Code)
	}
	if w := do(t, s, addrA, "GET", "/config", nil, 0); w.Code != 200 || w.Body.String() != string(cfg) {
		t.Fatalf("GET /config: %d %q", w.Code, w.Body)
	}
	if fi, err := os.Stat(filepath.Join(dir, idA, "config")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v, %v", fi, err)
	}
	// It is never replaced, as in rest-server.
	if w := do(t, s, addrA, "POST", "/config", []byte("another"), 0); w.Code != http.StatusForbidden {
		t.Fatalf("second POST /config: %d", w.Code)
	}
	if r.UsedBytes() != AllocUnit {
		t.Fatalf("used %d, want one unit", r.UsedBytes())
	}
}

// TestRescanExactWhileBusy: a rescan while objects are stored and
// deleted leaves the count equal to what is on disk (findings: a delete
// during the walk was subtracted twice, and an upload during the walk
// counted twice).
func TestRescanExactWhileBusy(t *testing.T) {
	s, dir := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: false, QuotaBytes: 1 << 30})
	initRepo(t, s, addrA)
	repoDir := filepath.Join(dir, idA)
	var names []string
	for i := range 600 {
		b, n := object(fmt.Sprintf("old %d", i), 100)
		if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != 200 {
			t.Fatal(w.Code)
		}
		names = append(names, n)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // deletes
		defer wg.Done()
		for _, n := range names {
			if w := do(t, s, addrA, "DELETE", "/data/"+n, nil, 0); w.Code != 200 {
				t.Errorf("DELETE: %d", w.Code)
			}
		}
	}()
	go func() { // uploads
		defer wg.Done()
		for i := range 800 {
			b, n := object(fmt.Sprintf("new %d", i), 5000)
			if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != 200 {
				t.Errorf("POST: %d", w.Code)
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	var exact, busy int
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		switch err := r.Rescan(); {
		case err == nil:
			exact++
		case errors.Is(err, ErrBusy):
			busy++
		default:
			t.Fatal(err)
		}
	}
	t.Logf("rescans while busy: %d exact, %d gave up", exact, busy)
	used, files, err := scan(context.Background(), repoDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, gotFiles := r.ledger.usage(); got != used || gotFiles != files {
		t.Fatalf("count %d bytes in %d files, on disk %d bytes in %d files", got, gotFiles, used, files)
	}
	// And once quiet, a rescan always succeeds.
	if err := r.Rescan(); err != nil {
		t.Fatal(err)
	}
}

// TestRescanDiscardsRacedWalk: an upload that completes after the walk
// has passed its directory makes the walk's result stale; Rescan must not
// apply it (the upload would be lost from the count) but walk again, and
// give up with ErrBusy if that keeps happening.
func TestRescanDiscardsRacedWalk(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 30})
	initRepo(t, s, addrA)
	i := 0
	rescanWalked = func() {
		i++
		b, n := object(fmt.Sprintf("raced %d", i), 5000)
		if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != 200 {
			t.Errorf("upload: %d", w.Code)
		}
	}
	err := r.Rescan()
	rescanWalked = nil
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Rescan with an upload after every walk: %v, want ErrBusy", err)
	}
	if want := int64(i) * 2 * AllocUnit; int64(r.UsedBytes()) != want {
		t.Fatalf("used %d after %d raced uploads, want %d", r.UsedBytes(), i, want)
	}
	if err := r.Rescan(); err != nil || int64(r.UsedBytes()) != int64(i)*2*AllocUnit {
		t.Fatalf("quiet rescan: used %d, %v", r.UsedBytes(), err)
	}
}

// TestBodyDeadlineClearedAtEnd: once an upload's body has been read, a
// handler may take longer than bodyStallTimeout to store it (fsync on a
// slow disk) without net/http's watch of the connection failing on the
// stale deadline and cancelling the request.
func TestBodyDeadlineClearedAtEnd(t *testing.T) {
	setStallTimeout(t, 200*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		watchBody(w, req)
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		time.Sleep(4 * bodyStallTimeout) // storing it
		if err := req.Context().Err(); err != nil {
			http.Error(w, "request cancelled: "+err.Error(), 500)
		}
	}))
	defer srv.Close()
	resp, err := http.Post(srv.URL, "application/octet-stream", bytes.NewReader(make([]byte, 100_000)))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestAddCancelled(t *testing.T) {
	s, _ := newService(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Add(ctx, idA, addrA, Policy{QuotaBytes: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Add with a cancelled context: %v", err)
	}
	if s.Repo(idA) != nil {
		t.Fatal("registered anyway")
	}
}

// serveLoopback serves s on a loopback listener, the partner being
// 127.0.0.1.
func serveLoopback(t *testing.T, s *Service) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	return ln.Addr().String()
}

func setStallTimeout(t *testing.T, d time.Duration) {
	old := bodyStallTimeout
	bodyStallTimeout = d
	t.Cleanup(func() { bodyStallTimeout = old })
}

// waitClosed waits until the server closes c (EOF or reset), reading and
// discarding whatever it sends first. It fails the test after limit.
func waitClosed(t *testing.T, c net.Conn, limit time.Duration) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(limit))
	buf := make([]byte, 4096)
	for {
		_, err := c.Read(buf)
		if err == nil {
			continue
		}
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatalf("the server did not close the connection within %v", limit)
		}
		return
	}
}

// TestStalledUploadIsDropped: an upload whose body stops arriving is
// given up after bodyStallTimeout, which frees the connection slot, the
// reservation and the temporary file (finding: 32 stalled uploads held
// every slot for good, and further connections were closed unanswered).
func TestStalledUploadIsDropped(t *testing.T) {
	setStallTimeout(t, 300*time.Millisecond)
	s, dir := newService(t)
	r := mustAdd(t, s, idA, netip.MustParseAddr("127.0.0.1"), Policy{AppendOnly: true, QuotaBytes: 1 << 30})
	initRepo(t, s, netip.MustParseAddr("127.0.0.1"))
	addr := serveLoopback(t, s)

	var conns []net.Conn
	for i := range MaxConnsPerRepo {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, name := object(fmt.Sprintf("stalled %d", i), 10)
		fmt.Fprintf(c, "POST /data/%s HTTP/1.1\r\nHost: x\r\nContent-Length: 1000000\r\n\r\n", name)
		c.Write(make([]byte, 1000)) // then nothing more
		conns = append(conns, c)
	}
	// Each is dropped once its body has stalled for 300 ms.
	for _, c := range conns {
		waitClosed(t, c, 5*time.Second)
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.openConns() > 0 || r.ledger.resBytes != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("after the stalls: %d connections open, %d bytes reserved", r.openConns(), r.ledger.resBytes)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if used, files, _ := scan(context.Background(), filepath.Join(dir, idA), false); used != 0 || files != 0 {
		t.Fatalf("stalled uploads left %d files", files)
	}
	filepath.WalkDir(filepath.Join(dir, idA), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("left behind: %s", p)
		}
		return nil
	})

	// The partner is served again.
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + addr + "/keys/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after the stalls: %d", resp.StatusCode)
	}
}

// TestUploadDeadlineCleared: a completed upload leaves no deadline on its
// keep-alive connection, so the next request on it works however long it
// comes after; and an upload that is answered early (507) without its
// body arriving is not left waiting for ever.
func TestUploadDeadlineCleared(t *testing.T) {
	setStallTimeout(t, 300*time.Millisecond)
	s, _ := newService(t)
	lo := netip.MustParseAddr("127.0.0.1")
	mustAdd(t, s, idA, lo, Policy{AppendOnly: true, QuotaBytes: 1 << 20})
	initRepo(t, s, lo)
	addr := serveLoopback(t, s)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rd := bufio.NewReader(c)
	send := func(method, path string, body []byte) int {
		t.Helper()
		fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n", method, path, len(body))
		c.Write(body)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(rd, nil)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	b, n := object("kept alive", 5000)
	if code := send("POST", "/data/"+n, b); code != 200 {
		t.Fatalf("upload: %d", code)
	}
	time.Sleep(time.Second) // longer than the stall timeout
	if code := send("GET", "/data/"+n, nil); code != 200 {
		t.Fatalf("next request on the same connection: %d", code)
	}
	b2, n2 := object("second upload", 5000)
	if code := send("POST", "/data/"+n2, b2); code != 200 {
		t.Fatalf("second upload on the same connection: %d", code)
	}

	// A full repository answers 507 without reading the body. If the
	// client then sends nothing, net/http's attempt to discard the small
	// body ends at the stall deadline instead of blocking for ever.
	full := netip.MustParseAddr("127.0.0.1")
	s.Remove(idA)
	mustAdd(t, s, idB, full, Policy{AppendOnly: true, QuotaBytes: 0})
	c2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	fmt.Fprintf(c2, "POST /data/%s HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n", strings.Repeat("ab", 32))
	c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c2), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("upload to a full repository: %d", resp.StatusCode)
	}
	waitClosed(t, c2, 5*time.Second)
}
