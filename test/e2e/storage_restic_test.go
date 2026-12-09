package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStorageResticRoundTrip is the M4 end-to-end test of plan §16: real
// restic init, backup, snapshots and restore through each box's forwarder
// and the WireGuard tunnel, in both directions at the same time, and the
// restored files are compared byte for byte (and by mode) with the
// originals.
func TestStorageResticRoundTrip(t *testing.T) {
	t.Parallel()
	findRestic(t) // skip early
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	pAB, pBA := w.pair(a, b, 500_000_000, 500_000_000) // pAB: A's view of B

	wantURL := regexp.MustCompile(`^rest:http://(` + regexp.QuoteMeta(w.loopbackAddr(2)) + `|` + regexp.QuoteMeta(w.loopbackAddr(3)) + `):84\d\d/$`)
	if !wantURL.MatchString(pAB.RepoURL) || !wantURL.MatchString(pBA.RepoURL) {
		t.Fatalf("repository URLs %q, %q", pAB.RepoURL, pBA.RepoURL)
	}

	// Each direction backs up its own generated tree to the other box.
	type job struct {
		name  string
		repo  string
		store *box   // the box holding the repository
		pid   string // pairing id on the storing box
	}
	jobs := []job{
		{"A->B", pAB.RepoURL, b, pBA.ID},
		{"B->A", pBA.RepoURL, a, pAB.ID},
	}
	// The trees are made here, in the test goroutine, because the helpers
	// stop the test with t.Fatal, which only the test goroutine may call.
	// The jobs below report failures with t.Errorf and return.
	srcs := make([]string, len(jobs))
	targets := make([]string, len(jobs))
	runners := make([]*restic, len(jobs))
	for i, j := range jobs {
		srcs[i] = filepath.Join(t.TempDir(), "src")
		genTree(t, srcs[i], 6_000_000, int64(i+1))
		targets[i] = t.TempDir()
		runners[i] = newRestic(t, j.repo, "pw-"+j.name)
	}
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src, r := srcs[i], runners[i]
			for _, step := range []struct {
				limit time.Duration
				args  []string
			}{
				{time.Minute, []string{"init"}},
				{2 * time.Minute, []string{"backup", src}},
				{time.Minute, []string{"snapshots"}},
				{2 * time.Minute, []string{"restore", "latest", "--target", targets[i]}},
				{2 * time.Minute, []string{"check"}},
			} {
				out, err := r.run(step.limit, step.args...)
				if err != nil {
					t.Errorf("%s: restic %s: %v\n%s", j.name, strings.Join(step.args, " "), err, out)
					return
				}
				if step.args[0] == "snapshots" && !strings.Contains(out, "1 snapshots") {
					t.Errorf("%s: snapshots: %s", j.name, out)
				}
			}
			compareTrees(t, src, filepath.Join(targets[i], src)) // reports with t.Errorf
			// The data really is in the storing box's repos/<pairing_id>/.
			if _, err := os.Stat(filepath.Join(j.store.repoDir(j.pid), "config")); err != nil {
				t.Errorf("%s: no repository config on the storing server: %v", j.name, err)
			}
			if n := dirSize(t, j.store.repoDir(j.pid)); n < 5_000_000 {
				t.Errorf("%s: repository holds only %d bytes", j.name, n)
			}
		}()
	}
	wg.Wait()
}
