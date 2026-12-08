package e2e

// Secrets in the S2 paths (contracts §19.2.1, §19.8, §19.9): the household
// key and the set passwords never show up in argv, the environment or the
// stdin file of a restic child, in logs, events, status or other local
// answers, on the wire, or on a friend's disk; labels are nowhere on the
// friend.

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// procSampler looks at every restic child of this process many times a
// second while it runs, and keeps what it saw.
type procSampler struct {
	stop chan struct{}
	wg   sync.WaitGroup

	mu       sync.Mutex
	pids     map[int]bool
	backups  [][]string // argv of every restic backup seen
	problems []string
}

func startSampler(secrets map[string]string, dataDir string) *procSampler {
	s := &procSampler{stop: make(chan struct{}), pids: map[int]bool{}}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			for _, p := range resticChildren() {
				s.look(p, secrets)
			}
			select {
			case <-s.stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	return s
}

func (s *procSampler) look(p procInfo, secrets map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := !s.pids[p.PID]
	s.pids[p.PID] = true
	argv, env := strings.Join(p.Argv, "\x00"), strings.Join(p.Env, "\x00")
	for name, sec := range secrets {
		if strings.Contains(argv, sec) {
			s.problems = append(s.problems, name+" in the argv of restic "+strings.Join(p.Argv[1:], " "))
		}
		if strings.Contains(env, sec) {
			s.problems = append(s.problems, name+" in the environment of restic "+itoa(p.PID))
		}
	}
	for _, e := range p.Env {
		if strings.HasPrefix(e, "RESTIC_PASSWORD") || strings.HasPrefix(e, "RESTIC_REPOSITORY") || strings.HasPrefix(e, "RESTIC_KEY_HINT") {
			s.problems = append(s.problems, "restic "+itoa(p.PID)+" has "+strings.SplitN(e, "=", 2)[0]+" in its environment (§19.9: built from scratch)")
		}
	}
	for i, a := range p.Argv {
		if strings.HasPrefix(a, "--password") || a == "-p" || strings.HasPrefix(a, "--key-hint=") {
			s.problems = append(s.problems, "restic is given "+a+": the password must come on stdin (§19.9)")
		}
		// --key-hint names a key file of the repository (its 64-hex
		// name under keys/, which the storing friend sees anyway), never
		// a password (§19.12 as built).
		if a == "--key-hint" && (i+1 >= len(p.Argv) || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(p.Argv[i+1])) {
			s.problems = append(s.problems, "restic is given --key-hint without a key id: the password must come on stdin (§19.9)")
		}
	}
	// Standard input must be a pipe (or /dev/null once consumed), never a
	// file that holds the password.
	if first && p.FD0 != "" && strings.HasPrefix(p.FD0, "/") && p.FD0 != "/dev/null" && !strings.HasPrefix(p.FD0, "/dev/pts") {
		s.problems = append(s.problems, "restic "+itoa(p.PID)+" reads stdin from the file "+p.FD0)
	}
	if first && sliceHas(p.Argv, "backup") {
		s.backups = append(s.backups, p.Argv)
	}
}

func (s *procSampler) finish() *procSampler {
	close(s.stop)
	s.wg.Wait()
	return s
}

// TestBackupSecrets runs init, backup, mirror, restore and (through the
// whole life of the boxes) status polls with a sampler on the restic
// children, then searches every surface for the household key, the set
// password and the label.
//
// It does not call t.Parallel: the sampler looks at every restic child of
// the test process, and the restic that other tests run themselves (the
// restic helper) carries RESTIC_PASSWORD in its environment by design.
// Serial tests run before any parallel one starts, so here every restic
// child is one of this test's daemons'.
func TestBackupSecrets(t *testing.T) {
	findRestic(t)
	w := newWorld(t)
	recA, recB := &recorder{}, &recorder{}
	a := w.startS2Box("alice-nas", 2, recA)
	b := w.startS2Box("bob-pi", 3, recB)
	w.pair(a, b, 500_000_000, 500_000_000)

	label := "bwf-canary-" + randHex(8)
	src := srcDir(t, 99)
	// Paused, so that nothing runs before the sampler does.
	set := a.mustAPI(http.MethodPost, "/v1/sets", map[string]any{"label": label, "sources": []string{src}, "destinations": []string{b.name}, "paused": true})
	id := setID(t, set)
	key := a.householdKey()
	pw := setPassword(t, key, id)
	secrets := map[string]string{"household key": keyForms(key)[0], "household key (hex)": keyForms(key)[4],
		"household key (url)": keyForms(key)[3], "set password": pw}

	sm := startSampler(secrets, a.dataDir)
	a.mustAPI(http.MethodPut, "/v1/sets/"+id, map[string]any{"paused": false})
	a.backupNow(id)
	remote := remoteSet(b, a.name, id)
	a.waitMirrored(id, remote, 90*time.Second)
	addFile(t, src, "more.bin", 400_000)
	a.backupNow(id)
	a.waitMirrored(id, remote, 90*time.Second)
	a.mustCLI("", "restore", id, "--from", b.name, "--target", filepath.Join(t.TempDir(), "r1"), "--wait")
	a.mustCLI("", "restore", id, "--from", "local", "--target", filepath.Join(t.TempDir(), "r2"), "--wait")
	sm.finish()

	sm.mu.Lock()
	if len(sm.pids) < 3 {
		t.Errorf("the sampler saw only %d restic processes (init, backup, restores expected): the check is weak", len(sm.pids))
	}
	if len(sm.backups) == 0 {
		t.Fatalf("the sampler never saw a restic backup: argv cannot be checked")
	}
	for _, p := range sm.problems {
		t.Errorf("restic child: %s", p)
	}
	// The argv of a backup is the one in §19.9.
	argv := strings.Join(sm.backups[0], " ")
	for _, want := range []string{"backup", "--json", "--host bwf", "--tag bwf-set", "--tag bwf-label:", "--exclude=" + a.dataDir} {
		if !strings.Contains(argv, want) {
			t.Errorf("restic backup argv lacks %q:\n%s", want, argv)
		}
	}
	sm.mu.Unlock()

	// Every surface of A that must not hold the key or the password. (The
	// recovery sheet is the one answer that has the key, and is not read.)
	forms := map[string]string{}
	for i, f := range keyForms(key) {
		forms["key form "+itoa(i)] = f
	}
	forms["set password"] = pw
	forms["set password (std base64 padded)"] = pw + "="
	var hits []string
	hits = append(hits, leaks(forms, "the daemon logs", []byte(w.logs.String()))...)
	for _, bx := range []*box{a, b} {
		for _, path := range []string{"/v1/status", "/v1/partners/" + a.name, "/v1/partners/" + b.name, "/v1/events", "/v1/alerts", "/v1/settings",
			"/v1/diagnose", "/v1/sets", "/v1/sets/" + id, "/v1/sets/" + id + "/snapshots?from=local", "/v1/recovery", "/v1/recovery/remote-sets"} {
			_, text := bx.apiText(http.MethodGet, path, nil)
			hits = append(hits, leaks(forms, bx.name+" GET "+path, []byte(text))...)
		}
		for _, args := range [][]string{{"status"}, {"set", "list"}, {"set", "show", id}, {"recovery"}, {"snapshots", id}} {
			o, e, _ := bx.cli("", args...)
			hits = append(hits, leaks(forms, bx.name+" bwf "+strings.Join(args, " "), []byte(o+e))...)
		}
	}
	hits = append(hits, leaks(forms, "bytes A wrote into the tunnel", recA.bytes())...)
	hits = append(hits, leaks(forms, "bytes B wrote into the tunnel", recB.bytes())...)
	hits = append(hits, treeContains(t, b.dataDir, forms)...)
	// A's disk: the password is never stored (§19.2.2); the key is in
	// state.json (0600) and nowhere else.
	pwOnly := map[string]string{"set password": pw}
	hits = append(hits, treeContains(t, a.dataDir, pwOnly)...)
	filepath.WalkDir(a.dataDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || strings.HasPrefix(d.Name(), "state.json") {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil {
			rel, _ := filepath.Rel(a.dataDir, p)
			hits = append(hits, leaks(map[string]string{"key": keyForms(key)[0], "key hex": keyForms(key)[4]}, "A's file "+rel, data)...)
		}
		return nil
	})
	if len(hits) > 0 {
		t.Errorf("secrets found where they must not be: %v", hits)
	}
	if st, err := os.Stat(filepath.Join(a.dataDir, "state.json")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode = %v (%v), want 0600", st.Mode().Perm(), err)
	}
	if st, err := os.Stat(filepath.Join(a.dataDir, "sets")); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("<data>/sets mode = %v (%v), want 0700 (§19.9)", st.Mode().Perm(), err)
	}

	// Labels: on A, not on B (wire, disk, log, local answers).
	lf := canaryForms(label)
	if !strings.Contains(a.apiGetText("/v1/sets/"+id), label) {
		t.Fatalf("A's own answer lacks the label (the search could not find a leak)")
	}
	var lh []string
	lh = append(lh, leaks(lf, "bytes A wrote into the tunnel", recA.bytes())...)
	lh = append(lh, leaks(lf, "bytes B wrote into the tunnel", recB.bytes())...)
	lh = append(lh, treeContains(t, b.dataDir, lf)...)
	lh = append(lh, leaks(lf, "B's log lines", []byte(logLinesOf(w, "bob-pi")))...)
	for _, path := range []string{"/v1/status", "/v1/partners/alice-nas", "/v1/events", "/v1/alerts", "/v1/settings", "/v1/diagnose", "/v1/recovery/remote-sets"} {
		lh = append(lh, leaks(lf, "B's GET "+path, []byte(b.apiGetText(path)))...)
	}
	// The label does travel to B, but only inside restic's encryption: a
	// holder of the password reads it from the snapshot tag.
	tagged := false
	for _, s := range snapshotsJSON(t, a.setRestic(t, b.name, id)) {
		if tags, _ := s["tags"].([]any); len(tags) > 0 && strings.Contains(dump(tags), "bwf-label:") {
			tagged = true
		}
	}
	if !tagged {
		t.Errorf("the mirror's snapshots carry no bwf-label tag")
	}
	if len(lh) > 0 {
		t.Errorf("the label leaked to B: %v", lh)
	}
}
