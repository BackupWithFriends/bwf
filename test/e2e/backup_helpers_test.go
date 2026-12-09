package e2e

// Helpers for the M5b slice 2 tests (contracts §19.9 to §19.12): the
// restic runner, the mirror engine, scrub, restore and household recovery.
//
// Like the S1 helpers, these talk to the local API with raw JSON and run
// the real bwf binary, so that this package compiles whatever the state
// of the implementation. The only Go API they use is the test hooks of
// contracts §19.14: daemon.Config.ResticPath and the S2 daemon.Timing
// fields (MirrorInterval, MirrorRetry, MirrorRetryMax, ScrubInterval,
// ScrubRate).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// ---------------------------------------------------------------------
// Starting boxes that run restic.

// s2Restic finds restic (skipping the test when there is none) and
// returns its absolute path, which the helpers pass to every daemon they
// start as daemon.Config.ResticPath (bwfd's --restic). A daemon started
// without it finds the same restic through BWF_RESTIC, which TestMain
// sets for the whole process (setResticEnv): t.Setenv would rule out
// t.Parallel.
func s2Restic(t *testing.T) string {
	t.Helper()
	bin, err := filepath.Abs(findRestic(t))
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

// tuneS2Timing shortens the S2 timers of tm through the test hooks
// contracts §19.14 names: daemon.Timing.MirrorInterval, MirrorRetry,
// MirrorRetryMax and ScrubInterval (durations) and ScrubRate (bytes per
// second).
func tuneS2Timing(t *testing.T, tm *daemon.Timing) {
	t.Helper()
	tm.MirrorInterval = 2 * time.Second
	tm.MirrorRetry = 2 * time.Second
	tm.MirrorRetryMax = 2 * time.Second
	tm.ScrubInterval = 1 * time.Second
	tm.ScrubRate = 1 << 30
}

// startS2Box starts a box with the M5 fast timers, the S2 timers
// shortened, restic configured and, if rec is not nil, every tunnel
// connection recorded. n is the loopback address of its forwarder.
func (w *world) startS2Box(name string, n int, rec *recorder) *box {
	w.t.Helper()
	bin := s2Restic(w.t)
	return w.startS2BoxWith(name, n, rec, bin)
}

// startS2BoxWith is startS2Box with an explicit restic path for the
// daemon (the restic-missing tests).
func (w *world) startS2BoxWith(name string, n int, rec *recorder, resticPath string) *box {
	w.t.Helper()
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		tuneS2Timing(w.t, &tm)
		c.Timing = &tm
		c.ResticPath = resticPath // daemon.Config.ResticPath, §19.14
		if rec != nil {
			hookTunnel(w.t, c, rec)
		}
	})
	b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	b.setManualEndpoint()
	return b
}

// ---------------------------------------------------------------------
// Sets, runs and mirror state through the local API.

// getSet returns GET /v1/sets/<id>.
func (b *box) getSet(id string) map[string]any {
	b.w.t.Helper()
	return b.mustAPI(http.MethodGet, "/v1/sets/"+id, nil)
}

// runNow starts a backup of the set (POST /v1/sets/{ref}/run, §19.9).
// 409 means one is already running, which is as good. A 404 or 405 means
// the S2 endpoint does not exist yet, and every S2 test would only time
// out, so it fails at once.
func (b *box) runNow(id string) {
	b.w.t.Helper()
	code, text := b.apiText(http.MethodPost, "/v1/sets/"+id+"/run", map[string]any{})
	switch {
	case code/100 == 2, code == http.StatusConflict:
	case code == http.StatusNotFound || code == http.StatusMethodNotAllowed:
		b.w.t.Fatalf("S2 is not implemented: POST /v1/sets/%s/run = %d %s", id, code, text)
	default:
		b.w.t.Fatalf("%s: POST /v1/sets/%s/run = %d %s", b.name, id, code, text)
	}
}

// setRun reads the "run" object of a set answer (§19.9 SetRun).
type setRun struct {
	State         string
	LastRunAt     time.Time
	LastSuccessAt time.Time
	LastError     string
	Snapshots     int
	SizeBytes     uint64
	Raw           map[string]any
}

func runOf(set map[string]any) setRun {
	m, _ := set["run"].(map[string]any)
	r := setRun{Raw: m}
	if m == nil {
		return r
	}
	r.State, _ = m["state"].(string)
	r.LastRunAt = asTime(m["last_run_at"])
	r.LastSuccessAt = asTime(m["last_success_at"])
	r.LastError, _ = m["last_error"].(string)
	r.Snapshots = int(asUint(m["snapshots"]))
	r.SizeBytes = asUint(m["size_bytes"])
	return r
}

// waitBackupAfter waits until the set has a successful run later than
// prev and none is running, and returns that run.
func (b *box) waitBackupAfter(id string, prev time.Time, budget time.Duration) setRun {
	b.w.t.Helper()
	var r setRun
	waitFor(b.w.t, budget, b.name+" backup of "+id[:8], func() string {
		r = runOf(b.getSet(id))
		if r.Raw == nil {
			return "the set has no run object"
		}
		if r.State == "running" || !r.LastSuccessAt.After(prev) {
			return fmt.Sprintf("run = %v", r.Raw)
		}
		return ""
	})
	return r
}

// backupNow runs the set and waits for the new snapshot.
func (b *box) backupNow(id string) setRun {
	b.w.t.Helper()
	prev := runOf(b.getSet(id)).LastSuccessAt
	b.runNow(id)
	return b.waitBackupAfter(id, prev, 2*time.Minute)
}

// destOf returns the destination entry of a set answer for a partner
// (matched by partner_id, or by the partner name).
func destOf(set map[string]any, partnerID, partnerName string) map[string]any {
	l, _ := set["destinations"].([]any)
	for _, e := range l {
		m, _ := e.(map[string]any)
		if m == nil {
			continue
		}
		if m["partner_id"] == partnerID || m["partner"] == partnerName {
			return m
		}
	}
	return nil
}

// mirrorOf returns the per-destination mirror state of a destination
// entry: Set.Destinations[].mirror (contracts §19.10.1).
func mirrorOf(dest map[string]any) map[string]any {
	m, _ := dest["mirror"].(map[string]any)
	return m
}

// mirrorTime reads one of the §19.10.1 mirror fields as a time.
func mirrorTime(dest map[string]any, key string) time.Time {
	return asTime(mirrorOf(dest)[key])
}

func mirrorNum(dest map[string]any, key string) (uint64, bool) {
	v, ok := mirrorOf(dest)[key]
	if !ok || v == nil {
		return 0, false
	}
	return asUint(v), true
}

func mirrorErr(dest map[string]any) string {
	s, _ := mirrorOf(dest)["last_error"].(string)
	return s
}

// warningOf returns the warning with this code from a "warnings" list of
// a decoded answer (Status.Warnings, Set.Warnings), or nil.
func warningOf(v map[string]any, code string) map[string]any {
	l, _ := v["warnings"].([]any)
	for _, e := range l {
		if m, _ := e.(map[string]any); m != nil && m["code"] == code {
			return m
		}
	}
	return nil
}

// ---------------------------------------------------------------------
// Repositories on disk.

// localRepo is where a box keeps its own repository of a set (§19.9).
func (b *box) localRepo(setID string) string {
	return filepath.Join(b.dataDir, "sets", setID, "repo")
}

// remoteSet is where the storing box keeps a partner's set repository.
func remoteSet(storing *box, ownerName, setID string) string {
	return filepath.Join(storing.repoDir(storing.partner(ownerName).ID), "sets", setID)
}

var objectName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// objectNames returns the restic object names of a repository directory
// (§19.10: 64 hex characters in data/<2 hex>/, index/, keys/ and
// snapshots/, plus config) mapped to their path relative to dir.
func objectNames(dir string) map[string]string {
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "config" {
			out["config"] = rel
			return nil
		}
		top := strings.SplitN(rel, string(filepath.Separator), 2)[0]
		if top == "data" || top == "index" || top == "keys" || top == "snapshots" {
			if objectName.MatchString(d.Name()) {
				out[d.Name()] = rel
			}
		}
		return nil
	})
	return out
}

// missingFrom returns the names in want that are not in have, sorted.
func missingFrom(want, have map[string]string) []string {
	var out []string
	for n := range want {
		if _, ok := have[n]; !ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// waitMirrored waits until every object of the local repository is in the
// remote directory and the remote has a snapshot.
func (b *box) waitMirrored(setID, remoteDir string, budget time.Duration) {
	b.w.t.Helper()
	waitFor(b.w.t, budget, "the mirror of "+setID[:8]+" on "+filepath.Base(filepath.Dir(filepath.Dir(remoteDir))), func() string {
		local := objectNames(b.localRepo(setID))
		remote := objectNames(remoteDir)
		var snaps int
		for _, rel := range remote {
			if strings.HasPrefix(rel, "snapshots") {
				snaps++
			}
		}
		if len(local) == 0 {
			return "no local objects yet"
		}
		if m := missingFrom(local, remote); len(m) > 0 || snaps == 0 {
			return fmt.Sprintf("%d of %d local objects are not on the friend yet, %d snapshots there", len(m), len(local), snaps)
		}
		return ""
	})
}

// setRestic returns a restic helper for a set's mirror on a partner,
// through the forwarder, with the derived password (§19.2.2).
func (b *box) setRestic(t *testing.T, partnerName, setID string) *restic {
	t.Helper()
	return newRestic(t, setRepoURL(b.rawPartner(partnerName), setID), setPassword(t, b.householdKey(), setID))
}

// localRestic is a restic helper for the box's own repository of a set.
func (b *box) localRestic(t *testing.T, setID string) *restic {
	t.Helper()
	return newRestic(t, b.localRepo(setID), setPassword(t, b.householdKey(), setID))
}

// snapshotsJSON runs `restic snapshots --json` and decodes it.
func snapshotsJSON(t *testing.T, r *restic) []map[string]any {
	t.Helper()
	out := r.must(2*time.Minute, "snapshots", "--json")
	var l []map[string]any
	if err := json.Unmarshal([]byte(out[strings.Index(out, "["):]), &l); err != nil {
		t.Fatalf("restic snapshots --json: %v\n%s", err, out)
	}
	return l
}

// replaceSource deletes the source tree and writes a new one, so that
// every pack of the earlier snapshots becomes unreferenced.
func replaceSource(t *testing.T, dir string, size int, seed int64) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	genTree(t, dir, size, seed)
}

// addFile writes n random bytes to a new file in dir.
func addFile(t *testing.T, dir, name string, n int) {
	t.Helper()
	buf := make([]byte, n)
	rand.Read(buf)
	if err := os.WriteFile(filepath.Join(dir, name), buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyTreeCP makes a byte-exact copy of src at dst (cp -a).
func copyTreeCP(t *testing.T, src, dst string) {
	t.Helper()
	if out, err := exec.Command("cp", "-a", src, dst).CombinedOutput(); err != nil {
		t.Fatalf("cp -a %s %s: %v\n%s", src, dst, err, out)
	}
}

// ---------------------------------------------------------------------
// Alerts: a webhook that keeps the whole body (the repository id too).

type hookMsg = map[string]any

type s2Webhook struct {
	URL  string
	mu   sync.Mutex
	msgs []hookMsg
}

func newS2Webhook(t *testing.T) *s2Webhook {
	h := &s2Webhook{}
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var m hookMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		h.msgs = append(h.msgs, m)
		h.mu.Unlock()
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	h.URL = "http://" + ln.Addr().String() + "/alert"
	return h
}

// count is the number of deliveries with this condition and state; repo
// "" matches any repository.
func (h *s2Webhook) count(condition, state, repo string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if m["condition"] == condition && m["state"] == state && (repo == "" || m["repository"] == repo) {
			n++
		}
	}
	return n
}

// all returns a copy of the deliveries so far.
func (h *s2Webhook) all() []hookMsg {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hookMsg(nil), h.msgs...)
}

func (h *s2Webhook) dump() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := json.Marshal(h.msgs)
	return string(raw)
}

// alertsOn turns the box's alerts on with the webhook; extra overrides
// the defaults of alertSettings (snapshot_max_age_s is 0, off).
func (b *box) alertsOn(h *s2Webhook, extra map[string]any) {
	b.w.t.Helper()
	b.putSettings(alertSettings(h.URL, extra))
}

// ---------------------------------------------------------------------
// restic child processes of the test process (the daemon runs in it).

type procInfo struct {
	PID  int
	Argv []string
	Env  []string
	FD0  string
}

// childProcs returns the processes whose parent is this test process.
func childProcs() []procInfo {
	var out []procInfo
	me := os.Getpid()
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		s := string(stat)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < 2 {
			continue
		}
		if ppid, _ := strconv.Atoi(f[1]); ppid != me {
			continue
		}
		cmd, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		fd0, _ := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", pid))
		p := procInfo{PID: pid, FD0: fd0}
		p.Argv = strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00")
		p.Env = strings.Split(strings.TrimRight(string(env), "\x00"), "\x00")
		out = append(out, p)
	}
	return out
}

// resticChildren are the child processes that run the restic binary.
func resticChildren() []procInfo {
	var out []procInfo
	for _, p := range childProcs() {
		if len(p.Argv) > 0 && filepath.Base(p.Argv[0]) == "restic" {
			out = append(out, p)
		}
	}
	return out
}

// randHex returns n random bytes as hex.
func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------------------------------------------------------------------
// state.json surgery for the recovery tests.

// wipeHousehold stops the box, removes the household key and the sets
// from its state.json (leaving everything else, including the pairings,
// byte for byte and the mode as it was) and moves <data>/sets away. It
// models a box that lost its household (§19.12 "Depends on M7").
func (b *box) wipeHousehold(keepSetsDir bool, partner string) {
	b.w.t.Helper()
	t := b.w.t
	port := b.status().Box.UDPPort
	b.stop()
	path := filepath.Join(b.dataDir, "state.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	top["recovery"] = json.RawMessage(`{"household_key": ""}`)
	top["sets"] = json.RawMessage(`[]`)
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if !keepSetsDir {
		if err := os.Rename(filepath.Join(b.dataDir, "sets"), filepath.Join(b.dataDir, "sets.lost")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	at := time.Now()
	b.cfg.UDPPort = &port
	b.start()
	b.waitPartner(partner, 60*time.Second, at)
}

// ---------------------------------------------------------------------
// Misc.

// anyContains reports whether text contains re (case-insensitive).
func anyContains(text, pattern string) bool {
	return regexp.MustCompile("(?i)" + pattern).MatchString(text)
}

// apiGetText is GET path as text.
func (b *box) apiGetText(path string) string {
	b.w.t.Helper()
	_, s := b.apiText(http.MethodGet, path, nil)
	return s
}

// eventsText is the box's /v1/events answer.
func (b *box) eventsText() string { return b.apiGetText("/v1/events") }
