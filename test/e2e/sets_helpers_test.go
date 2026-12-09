package e2e

// Helpers for the M5b slice 1 tests (contracts §19): backup sets, the
// household key and the recovery sheet, and multi-set storage.
//
// The tests talk to the local API with raw JSON (like the M5 health
// tests), so that they check the wire names of §19.4 rather than the Go
// types, and so that this package compiles whatever the state of the
// localapi client. The only link to the implementation's Go API is the
// daemon.Config field TunnelConnHook (§19.8).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// ---------------------------------------------------------------------
// Raw local API.

// apiText calls the local API and returns the status code and the raw
// body (for leak searches as well as decoding).
func (b *box) apiText(method, path string, body any) (int, string) {
	b.w.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			b.w.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	hc := &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(c, "unix", b.socket)
		}}}
	defer hc.CloseIdleConnections()
	req, err := http.NewRequest(method, "http://bwf"+path, rd)
	if err != nil {
		b.w.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		b.w.t.Fatalf("%s: %s %s: %v", b.name, method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// call is apiText with the JSON object decoded (nil if the body is not one).
func (b *box) call(method, path string, body any) (int, map[string]any) {
	b.w.t.Helper()
	code, text := b.apiText(method, path, body)
	var m map[string]any
	_ = json.Unmarshal([]byte(text), &m)
	return code, m
}

// mustAPI fails the test unless the call answers 2xx.
func (b *box) mustAPI(method, path string, body any) map[string]any {
	b.w.t.Helper()
	code, text := b.apiText(method, path, body)
	if code/100 != 2 {
		b.w.t.Fatalf("%s: %s %s = %d %s", b.name, method, path, code, text)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(text), &m)
	return m
}

// createSet creates a set through POST /v1/sets and returns its JSON.
// dests are partner refs; none means home only.
func (b *box) createSet(label string, sources []string, dests ...string) map[string]any {
	b.w.t.Helper()
	req := map[string]any{"label": label, "sources": sources}
	if len(dests) > 0 {
		req["destinations"] = dests
	}
	return b.mustAPI(http.MethodPost, "/v1/sets", req)
}

// setID returns the "id" of a set answer, checking its shape (§19.1: 16
// random bytes as 32 lowercase hex).
func setID(t *testing.T, set map[string]any) string {
	t.Helper()
	id, _ := set["id"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("set id %q is not 32 lowercase hex: %v", id, set)
	}
	return id
}

// newSetID returns a fresh random set id, for tests that act as a partner
// writing raw requests.
func newSetID(t *testing.T) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw[:])
}

// srcDir makes a small source tree and returns its path.
func srcDir(t *testing.T, seed int64) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "src")
	genTree(t, d, 300_000, seed)
	return d
}

// ---------------------------------------------------------------------
// The household key, read from state.json (the daemon's only copy).

// diskRecovery is the "recovery" object of state.json (§19.3.1).
type diskRecovery struct {
	HouseholdKey     string `json:"household_key"`
	SheetShownAt     string `json:"sheet_shown_at"`
	SheetConfirmedAt string `json:"sheet_confirmed_at"`
}

// recoveryOnDisk reads recovery and schema_version from the box's state file.
func (b *box) recoveryOnDisk() (rec diskRecovery, schema int) {
	b.w.t.Helper()
	raw, err := os.ReadFile(filepath.Join(b.dataDir, "state.json"))
	if err != nil {
		b.w.t.Fatal(err)
	}
	var s struct {
		SchemaVersion int          `json:"schema_version"`
		Recovery      diskRecovery `json:"recovery"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		b.w.t.Fatal(err)
	}
	return s.Recovery, s.SchemaVersion
}

// householdKey returns the 32-byte key from state.json, failing if there
// is none or it is malformed (§19.2.1: standard base64 with padding).
func (b *box) householdKey() []byte {
	b.w.t.Helper()
	rec, _ := b.recoveryOnDisk()
	if rec.HouseholdKey == "" {
		b.w.t.Fatalf("%s: state.json has no household key", b.name)
	}
	k, err := base64.StdEncoding.DecodeString(rec.HouseholdKey)
	if err != nil || len(k) != 32 {
		b.w.t.Fatalf("%s: household_key is not standard base64 of 32 bytes (%d bytes, %v)", b.name, len(k), err)
	}
	return k
}

// setPassword derives a set's restic password exactly as §19.2.2 says,
// independently of the implementation.
func setPassword(t *testing.T, key []byte, setID string) string {
	t.Helper()
	info, err := hex.DecodeString(setID)
	if err != nil || len(info) != 16 {
		t.Fatalf("bad set id %q", setID)
	}
	okm, err := hkdf.Key(sha256.New, key, []byte("bwf/v1/set-password"), string(info), 32)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(okm)
}

// keyForms returns every encoding of the key and of derived secrets that
// must never show up in a log or an answer: standard and URL base64 (with
// and without padding) and hex.
func keyForms(key []byte) []string {
	return []string{
		base64.StdEncoding.EncodeToString(key),
		strings.TrimRight(base64.StdEncoding.EncodeToString(key), "="),
		base64.URLEncoding.EncodeToString(key),
		base64.RawURLEncoding.EncodeToString(key),
		hex.EncodeToString(key),
	}
}

// ---------------------------------------------------------------------
// The recovery sheet (§19.2.3), re-implemented from the contract.

var (
	wordsOnce sync.Once
	wordList  []string
)

// words returns the 256-word pairing list, read from the source tree.
func words(t *testing.T) []string {
	t.Helper()
	wordsOnce.Do(func() {
		raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "pairing", "wordlist.txt"))
		if err != nil {
			return
		}
		for _, l := range strings.Split(string(raw), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				wordList = append(wordList, l)
			}
		}
	})
	if len(wordList) != 256 {
		t.Fatalf("word list has %d words, want 256", len(wordList))
	}
	return wordList
}

// sheetOf encodes key as the 8 rows (4 key words and a check word each)
// and the 2 final check words of format 1.
func sheetOf(t *testing.T, key []byte) (rows [8][5]string, final [2]string) {
	t.Helper()
	w := words(t)
	for r := 0; r < 8; r++ {
		for i := 0; i < 4; i++ {
			rows[r][i] = w[key[4*r+i]]
		}
		h := sha256.Sum256(append(append([]byte("bwf/v1/recovery-row"), byte(r)), key[4*r:4*r+4]...))
		rows[r][4] = w[h[0]]
	}
	c := sha256.Sum256(append([]byte("bwf/v1/recovery-check"), key...))
	final = [2]string{w[c[0]], w[c[1]]}
	return rows, final
}

// keyWord is the word that stands for key word number pos (1..32).
func keyWord(t *testing.T, key []byte, pos int) string {
	t.Helper()
	return words(t)[key[pos-1]]
}

// sheetFromAPI decodes a RecoverySheet answer into rows and final words.
func sheetFromAPI(t *testing.T, m map[string]any) (rows [8][5]string, final [2]string) {
	t.Helper()
	rr, _ := m["rows"].([]any)
	if len(rr) != 8 {
		t.Fatalf("sheet has %d rows, want 8: %v", len(rr), m["rows"])
	}
	for i, r := range rr {
		l, _ := r.([]any)
		if len(l) != 5 {
			t.Fatalf("sheet row %d has %d words, want 5", i+1, len(l))
		}
		for j, x := range l {
			rows[i][j], _ = x.(string)
		}
	}
	f, _ := m["final"].([]any)
	if len(f) != 2 {
		t.Fatalf("sheet has %d final words, want 2", len(f))
	}
	final[0], _ = f[0].(string)
	final[1], _ = f[1].(string)
	return rows, final
}

// ---------------------------------------------------------------------
// The bwf command line.

var (
	bwfOnce sync.Once
	bwfPath string
	bwfErr  error
)

// TestMain lowers the hold purge floor for the package before any box
// starts (hold_floor_test.go), sets the process-wide defaults that let the
// tests run in parallel (parallel_test.go), and removes the bwf binary
// that bwfBinary built, if any, once every test has run.
func TestMain(m *testing.M) {
	lowerPurgeFloorForPackage()
	setParallelDefault()
	setResticEnv()
	code := m.Run()
	if bwfPath != "" {
		os.RemoveAll(filepath.Dir(bwfPath))
	}
	os.Exit(code)
}

// bwfBinary builds cmd/bwf once per test run (CGO_ENABLED=0) and returns
// the binary. The tests run the real CLI against a box's socket.
func bwfBinary(t *testing.T) string {
	t.Helper()
	bwfOnce.Do(func() {
		dir, err := os.MkdirTemp("", "bwf-e2e-cli")
		if err != nil {
			bwfErr = err
			return
		}
		bwfPath = filepath.Join(dir, "bwf")
		cmd := exec.Command("go", "build", "-o", bwfPath, "./cmd/bwf")
		cmd.Dir = filepath.Join("..", "..")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			bwfErr = fmt.Errorf("go build ./cmd/bwf: %v\n%s", err, out)
		}
	})
	if bwfErr != nil {
		t.Fatal(bwfErr)
	}
	return bwfPath
}

// cli runs `bwf --socket S args...` with stdin and returns stdout, stderr
// and the exit code.
func (b *box) cli(stdin string, args ...string) (stdout, stderr string, code int) {
	b.w.t.Helper()
	cmd := exec.Command(bwfBinary(b.w.t), append([]string{"--socket", b.socket}, args...)...)
	cmd.Env = append(os.Environ(), "BWF_SOCKET=", "BWF_DATA=")
	cmd.Stdin = strings.NewReader(stdin)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		b.w.t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return o.String(), e.String(), exitCode(err)
	case <-time.After(2 * time.Minute):
		cmd.Process.Kill()
		b.w.t.Fatalf("bwf %v did not finish", args)
	}
	return
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

// mustCLI runs the CLI and fails the test unless it exits 0.
func (b *box) mustCLI(stdin string, args ...string) string {
	b.w.t.Helper()
	o, e, code := b.cli(stdin, args...)
	if code != 0 {
		b.w.t.Fatalf("%s: bwf %s: exit %d\nstdout: %s\nstderr: %s", b.name, strings.Join(args, " "), code, o, e)
	}
	return o
}

// confirmPrompt matches the prompt of `bwf recovery confirm` (§19.4.2):
// "Word 7 (row 2, word 3):".
var confirmPrompt = regexp.MustCompile(`Word (\d+) \(row \d+, word \d+\):\s*$`)

// cliConfirm runs `bwf recovery confirm`, answering each prompt with
// answer(position) on standard input (the only way words may be given).
// It returns the combined output and the exit code.
func (b *box) cliConfirm(answer func(pos int) string) (out string, code int) {
	b.w.t.Helper()
	t := b.w.t
	cmd := exec.Command(bwfBinary(t), "--socket", b.socket, "recovery", "confirm")
	cmd.Env = append(os.Environ(), "BWF_SOCKET=", "BWF_DATA=")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		rd := bufio.NewReader(stderr)
		var cur []byte
		for {
			c, err := rd.ReadByte()
			if err != nil {
				return
			}
			all.WriteByte(c)
			cur = append(cur, c)
			if m := confirmPrompt.FindSubmatch(cur); m != nil {
				var pos int
				fmt.Sscanf(string(m[1]), "%d", &pos)
				fmt.Fprintln(stdin, answer(pos))
				cur = cur[:0]
			}
			if c == '\n' {
				cur = cur[:0]
			}
		}
	}()
	timer := time.AfterFunc(time.Minute, func() { cmd.Process.Kill() })
	defer timer.Stop()
	<-finished
	err = cmd.Wait()
	return stdout.String() + all.String(), exitCode(err)
}

// ---------------------------------------------------------------------
// Set repositories through a forwarder or a tunnel.

// setRepoURL is the restic URL of set id through a partner's forwarder
// (§19.5.1: the default repository's URL plus sets/<id>/).
func setRepoURL(p map[string]any, id string) string {
	u, _ := p["repo_url"].(string)
	return strings.TrimSuffix(u, "/") + "/sets/" + id + "/"
}

// fwdAddr returns host:port of a "rest:http://host:port/..." URL.
func fwdAddr(url string) string {
	u := strings.TrimPrefix(url, "rest:http://")
	if i := strings.Index(u, "/"); i >= 0 {
		u = u[:i]
	}
	return u
}

// randObject returns n random bytes and the path of the object restic's
// REST protocol would store them under (its SHA-256 name).
func randObject(t *testing.T, typ string, n int) (path string, body []byte) {
	t.Helper()
	body = make([]byte, n)
	if _, err := rand.Read(body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return "/" + typ + "/" + hex.EncodeToString(sum[:]), body
}

// put uploads one random object of n bytes below prefix ("" or
// "/sets/<id>") and returns the status (0 and the error if the connection
// failed).
func put(t *testing.T, dial dialFunc, addr, prefix, typ string, n int) (int, error) {
	t.Helper()
	p, body := randObject(t, typ, n)
	r, err := rawHTTP(dial, addr, "POST", prefix+p, body, time.Minute)
	return r.Status, err
}

// createSetRepo creates a set repository the way restic init does and
// fails unless the storing box accepts it.
func createSetRepo(t *testing.T, dial dialFunc, addr, id string) {
	t.Helper()
	r, err := rawHTTP(dial, addr, "POST", "/sets/"+id+"/?create=true", nil, 20*time.Second)
	if err != nil || r.Status != http.StatusOK {
		t.Fatalf("creating set repository %s: %+v, %v", id, r, err)
	}
}

// controlStatus fetches GET /v1/status from a box's control port through
// a scripted partner's tunnel (§19.6) and returns the decoded answer.
func controlStatus(t *testing.T, tp tunnelPartner) map[string]any {
	t.Helper()
	addr := net.JoinHostPort(tp.boxAddr.String(), "8001")
	r, err := rawHTTP(tp.dial, addr, "GET", "/v1/status", nil, 20*time.Second)
	if err != nil || r.Status != http.StatusOK {
		t.Fatalf("GET /v1/status on the control port: %+v, %v", r, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
		t.Fatalf("control status is not JSON: %v\n%s", err, r.Body)
	}
	return m
}

// controlRepos returns the repository entries of a control status in order.
func controlRepos(m map[string]any) []map[string]any {
	var out []map[string]any
	l, _ := m["repositories"].([]any)
	for _, e := range l {
		if em, ok := e.(map[string]any); ok {
			out = append(out, em)
		}
	}
	return out
}

func repoIDs(rs []map[string]any) []string {
	var ids []string
	for _, r := range rs {
		id, _ := r["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// wantIDs is "default" followed by the sorted set ids (§19.6 order).
func wantIDs(sets ...string) []string {
	s := append([]string(nil), sets...)
	sort.Strings(s)
	return append([]string{"default"}, s...)
}

// listing returns the sorted entry names of dir (nil if it is missing).
func listing(dir string) []string {
	es, _ := os.ReadDir(dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// ---------------------------------------------------------------------
// Capturing what a box writes into the tunnel (§19.8).

// recorder keeps every byte a box wrote on any tunnel connection.
type recorder struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (r *recorder) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.buf.Bytes()...)
}

type recConn struct {
	net.Conn
	rec *recorder
}

func (c *recConn) Write(p []byte) (int, error) {
	c.rec.mu.Lock()
	c.rec.buf.Write(p)
	c.rec.mu.Unlock()
	return c.Conn.Write(p)
}

// hookTunnel installs rec as the box's daemon.Config.TunnelConnHook
// (§19.8), so that every byte the box writes on a tunnel connection,
// dialled or accepted, is recorded.
func hookTunnel(t *testing.T, cfg *daemon.Config, rec *recorder) {
	t.Helper()
	cfg.TunnelConnHook = func(_ netip.AddrPort, c net.Conn, _ bool) net.Conn { return &recConn{Conn: c, rec: rec} }
}

// canaryForms returns the marker and the encodings §19.8 lists, plus an
// upper-case form.
func canaryForms(marker string) map[string]string {
	m := []byte(marker)
	return map[string]string{
		"plain":      marker,
		"upper":      strings.ToUpper(marker),
		"base64":     base64.StdEncoding.EncodeToString(m),
		"base64url":  base64.URLEncoding.EncodeToString(m),
		"base64raw":  base64.RawStdEncoding.EncodeToString(m),
		"base64urlr": base64.RawURLEncoding.EncodeToString(m),
		"hex":        hex.EncodeToString(m),
	}
}

// leaks returns "form: where" for each form found in data.
func leaks(forms map[string]string, where string, data []byte) []string {
	var out []string
	for name, f := range forms {
		if bytes.Contains(data, []byte(f)) {
			out = append(out, name+" in "+where)
		}
	}
	sort.Strings(out)
	return out
}

// treeContains walks dir and returns the paths whose name or contents hold
// any of the forms.
func treeContains(t *testing.T, dir string, forms map[string]string) []string {
	t.Helper()
	var hits []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		for name, f := range forms {
			if strings.Contains(rel, f) {
				hits = append(hits, name+" in the name of "+rel)
			}
		}
		if d.Type().IsRegular() {
			// Sockets and lock files are skipped by IsRegular.
			if data, err := os.ReadFile(p); err == nil {
				hits = append(hits, leaks(forms, rel, data)...)
			}
		}
		return nil
	})
	return hits
}

// logLinesOf returns the lines of the shared log written by box name (the
// harness tags each line with box=<name>).
func logLinesOf(w *world, name string) string {
	var sb strings.Builder
	for _, l := range strings.Split(w.logs.String(), "\n") {
		if strings.Contains(l, "box="+name+" ") || strings.HasSuffix(l, "box="+name) {
			sb.WriteString(l + "\n")
		}
	}
	return sb.String()
}
