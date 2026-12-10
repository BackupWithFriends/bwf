package mirror

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/restic"
)

// fetchFrom is a FetchConfig for the friend's copy into dir.
func (f *friend) fetch(dir string) FetchConfig {
	return FetchConfig{Dir: dir, RemoteURL: f.url(), Client: f.srv.Client()}
}

// TestFetchBringsCopyHome: the fetched repository has every object of
// the friend's copy, passes restic check, and the fetch only read.
func TestFetchBringsCopyHome(t *testing.T) {
	b := newBox(t)
	f := newFriend(t, 1<<30)
	b.addFiles(4, 200_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	f.resetRequests()
	dir := filepath.Join(t.TempDir(), "repo.fetch")
	res, err := Fetch(context.Background(), f.fetch(dir))
	if err != nil || res.Files == 0 || res.Damaged != 0 {
		t.Fatalf("fetch: %+v %v", res, err)
	}
	if m := missing(objects(f.dir()), objects(dir)); len(m) > 0 {
		t.Fatalf("missing after the fetch: %v", m)
	}
	if err := b.check(dir); err != nil {
		t.Fatalf("restic check on the fetched copy: %v", err)
	}
	for _, r := range f.requests() {
		if !strings.HasPrefix(r, "GET ") {
			t.Errorf("a fetch sent %s", r)
		}
	}
	if fi, _ := os.Stat(dir); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	// Again: nothing to do.
	res, err = Fetch(context.Background(), f.fetch(dir))
	if err != nil || res.Files != 0 || res.AlreadyThere == 0 {
		t.Errorf("second fetch: %+v %v", res, err)
	}
}

// TestFetchResumes: a fetch interrupted after some objects resumes and
// downloads only the rest.
func TestFetchResumes(t *testing.T) {
	b := newBox(t)
	f := newFriend(t, 1<<30)
	b.addFiles(6, 100_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "repo.fetch")
	stop := errors.New("interrupted")
	cfg := f.fetch(dir)
	cfg.afterObject = func(n int64) error {
		if n == 2 {
			return stop
		}
		return nil
	}
	if res, err := Fetch(context.Background(), cfg); !errors.Is(err, stop) || res.Files != 2 {
		t.Fatalf("interrupted fetch: %+v %v", res, err)
	}
	total := len(objects(f.dir())) - 1 // without the config
	res, err := Fetch(context.Background(), f.fetch(dir))
	if err != nil || res.AlreadyThere != 2 || int(res.Files) != total-2 {
		t.Fatalf("resumed fetch: %+v %v (total %d)", res, err, total)
	}
	if err := b.check(dir); err != nil {
		t.Fatal(err)
	}
}

// TestFetchDamaged: an object whose content does not match its name is
// counted damaged and not kept; the fetch fails.
func TestFetchDamaged(t *testing.T) {
	b := newBox(t)
	f := newFriend(t, 1<<30)
	b.addFiles(2, 100_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	var victim string
	for n, rel := range objects(f.dir()) {
		if strings.HasPrefix(rel, "index/") {
			victim = n
		}
	}
	f.setRaw(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/"+victim) && r.Method == http.MethodGet {
			b, _ := os.ReadFile(filepath.Join(f.dir(), "index", victim))
			b[0] ^= 1
			w.Write(b)
			return true
		}
		return false
	})
	dir := filepath.Join(t.TempDir(), "repo.fetch")
	res, err := Fetch(context.Background(), f.fetch(dir))
	if !errors.Is(err, ErrDamaged) || res.Damaged != 1 {
		t.Fatalf("fetch: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "index", victim)); err == nil {
		t.Error("a damaged object was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "index", victim+".tmp")); err == nil {
		t.Error("a temporary file was kept")
	}
}

// TestMergeConfig: a merge refuses a copy with another config, and needs
// a local config; a merge adds what the local repository lacks.
func TestMergeConfig(t *testing.T) {
	b := newBox(t)
	f := newFriend(t, 1<<30)
	b.addFiles(2, 50_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	// A local repository with the same config but fewer objects: the
	// first copy, older; the merge brings the rest.
	local := filepath.Join(t.TempDir(), "repo")
	if _, err := Fetch(context.Background(), f.fetch(local)); err != nil {
		t.Fatal(err)
	}
	b.addFiles(1, 50_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	cfg := f.fetch(local)
	cfg.Merge = true
	res, err := Fetch(context.Background(), cfg)
	if err != nil || res.Files == 0 {
		t.Fatalf("merge: %+v %v", res, err)
	}
	if err := b.check(local); err != nil {
		t.Fatal(err)
	}
	// Another config: refused.
	os.WriteFile(filepath.Join(local, "config"), []byte("other"), 0o600)
	if _, err := Fetch(context.Background(), cfg); !errors.Is(err, ErrConfigDiffers) {
		t.Errorf("merge with another config: %v", err)
	}
	// No local config: a merge refuses.
	if _, err := Fetch(context.Background(), FetchConfig{Dir: t.TempDir(), RemoteURL: f.url(), Client: f.srv.Client(), Merge: true}); err == nil {
		t.Error("a merge into an empty directory worked")
	}
	// No copy on the friend.
	g := newFriend(t, 1<<20)
	if _, err := Fetch(context.Background(), g.fetch(t.TempDir())); !errors.Is(err, ErrNoRemote) {
		t.Errorf("no copy: %v", err)
	}
	_ = io.Discard
}

// mergeWorld is a local repository L, made from the friend's copy of
// backup 1, and the friend's copy f that then got backup 2: a merge from
// f has something to add to L.
type mergeWorld struct {
	b      *box
	f      *friend
	local  string
	before map[string]string // L's objects before the merge
	new    map[string]string // f's objects that L lacks
}

func newMergeWorld(t *testing.T) *mergeWorld {
	t.Helper()
	b := newBox(t)
	f := newFriend(t, 1<<30)
	b.addFiles(2, 300_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "repo")
	if _, err := Fetch(context.Background(), f.fetch(local)); err != nil {
		t.Fatal(err)
	}
	b.addFiles(2, 300_000)
	b.backup()
	if _, err := Round(context.Background(), f.config(b.repo.URL)); err != nil {
		t.Fatal(err)
	}
	w := &mergeWorld{b: b, f: f, local: local, before: objects(local), new: map[string]string{}}
	for n, rel := range objects(f.dir()) {
		if _, ok := w.before[n]; !ok {
			w.new[n] = rel
		}
	}
	return w
}

// merge merges f into L with restic check as the verifier.
func (w *mergeWorld) merge(t *testing.T) (FetchResult, error) {
	return Merge(context.Background(), MergeConfig{
		Dir: w.local, Stage: filepath.Join(filepath.Dir(w.local), "repo.merge"),
		RemoteURL: w.f.url(), Client: w.f.srv.Client(),
		Verify: func(_ context.Context, dir string) error { return w.b.check(dir) },
	})
}

// newOf returns a name of type typ among the objects L lacks.
func (w *mergeWorld) newOf(t *testing.T, typ string) string {
	t.Helper()
	for n, rel := range w.new {
		if strings.HasPrefix(rel, typ+"/") {
			return n
		}
	}
	t.Fatalf("no new %s object", typ)
	return ""
}

// unchanged checks that L holds exactly what it held before, passes
// restic check, and that no staging directory is left.
func (w *mergeWorld) unchanged(t *testing.T) {
	t.Helper()
	after := objects(w.local)
	if m, extra := missing(w.before, after), missing(after, w.before); len(m) > 0 || len(extra) > 0 {
		t.Errorf("the local repository changed: missing %v, added %v", m, extra)
	}
	if err := w.b.check(w.local); err != nil {
		t.Errorf("restic check of the local repository after the merge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.local), "repo.merge")); err == nil {
		t.Error("the staging directory was left")
	}
}

// TestMergeVerified: a merge adds the friend's newer objects; the local
// repository passes restic check, takes a new backup and restores it.
func TestMergeVerified(t *testing.T) {
	w := newMergeWorld(t)
	res, err := w.merge(t)
	if err != nil || res.Snapshots != 1 || int(res.Files) != len(w.new) {
		t.Fatalf("merge: %+v %v (new %d)", res, err, len(w.new))
	}
	if m := missing(objects(w.f.dir()), objects(w.local)); len(m) > 0 {
		t.Fatalf("missing after the merge: %v", m)
	}
	if err := w.b.check(w.local); err != nil {
		t.Fatal(err)
	}
	lb := &box{t: t, r: w.b.r, repo: restic.Repo{URL: w.local, Password: password}, src: w.b.src}
	w.b.addFiles(1, 100_000)
	lb.backup()
	if err := w.b.r.Restore(context.Background(), lb.repo, "latest", t.TempDir(), nil); err != nil {
		t.Fatalf("restore after the merge and a new backup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(w.local), "repo.merge")); err == nil {
		t.Error("the staging directory was left")
	}
	// Nothing new: nothing to do.
	if res, err := w.merge(t); err != nil || res.Files != 0 {
		t.Errorf("second merge: %+v %v", res, err)
	}
}

// TestMergeMissingPack: the friend lost a pack its index still names. The
// merge fails its check and adds nothing (a merged index naming a missing
// pack would make the next backup refer to data that is not there).
func TestMergeMissingPack(t *testing.T) {
	w := newMergeWorld(t)
	victim := w.newOf(t, "data")
	if err := os.Remove(filepath.Join(w.f.dir(), w.new[victim])); err != nil {
		t.Fatal(err)
	}
	if _, err := w.merge(t); !errors.Is(err, ErrVerify) {
		t.Fatalf("merge of a copy that lost a pack: %v, want %v", err, ErrVerify)
	}
	w.unchanged(t)
}

// TestMergeDamagedPack: a pack listed by the friend that answers 404, or
// whose content does not match its name, ends the merge before any index
// or snapshot is even asked for; the local repository is unchanged.
func TestMergeDamagedPack(t *testing.T) {
	for _, how := range []string{"404", "flipped"} {
		t.Run(how, func(t *testing.T) {
			w := newMergeWorld(t)
			victim := w.newOf(t, "data")
			path := filepath.Join(w.f.dir(), w.new[victim])
			w.f.setRaw(func(rw http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/"+victim) {
					return false
				}
				if how == "404" {
					http.NotFound(rw, r)
					return true
				}
				b, _ := os.ReadFile(path)
				b[0] ^= 1
				rw.Write(b)
				return true
			})
			w.f.resetRequests()
			res, err := w.merge(t)
			if !errors.Is(err, ErrDamaged) || res.Damaged != 1 {
				t.Fatalf("merge: %+v %v", res, err)
			}
			for _, r := range w.f.requests() {
				if strings.HasPrefix(r, "GET ") && (strings.Contains(r, "/index/") || strings.Contains(r, "/snapshots/")) &&
					!strings.HasSuffix(r, "/index/") && !strings.HasSuffix(r, "/snapshots/") {
					t.Errorf("after a damaged pack the merge still fetched %s", r)
				}
			}
			w.unchanged(t)
		})
	}
}

// TestMergeJunkIndex: a friend that serves a hash-named junk index file
// cannot get it into the local repository, and so not onto the other
// friends either.
func TestMergeJunkIndex(t *testing.T) {
	w := newMergeWorld(t)
	junk := []byte("this is not a restic index")
	sum := sha256.Sum256(junk)
	name := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(w.f.dir(), "index", name), junk, 0o600); err != nil {
		t.Fatal(err)
	}
	w.f.setRaw(func(rw http.ResponseWriter, r *http.Request) bool {
		// The listing is served from the area's ledger; add the planted
		// file to it.
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/index/") {
			ents, _ := os.ReadDir(filepath.Join(w.f.dir(), "index"))
			rw.Header().Set("Content-Type", mimeV2)
			var parts []string
			for _, e := range ents {
				fi, _ := e.Info()
				parts = append(parts, fmt.Sprintf(`{"name":%q,"size":%d}`, e.Name(), fi.Size()))
			}
			rw.Write([]byte("[" + strings.Join(parts, ",") + "]"))
			return true
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/index/"+name) {
			rw.Write(junk)
			return true
		}
		return false
	})
	if _, err := w.merge(t); !errors.Is(err, ErrVerify) {
		t.Fatalf("merge of a copy with a junk index: %v, want %v", err, ErrVerify)
	}
	w.unchanged(t)
	// A round to an honest friend carries nothing of it.
	g := newFriend(t, 1<<30)
	if _, err := Round(context.Background(), g.config(w.local)); err != nil {
		t.Fatal(err)
	}
	if _, ok := objects(g.dir())[name]; ok {
		t.Error("the junk index reached the honest friend")
	}
	if err := w.b.check(g.dir()); err != nil {
		t.Errorf("restic check of the honest friend's copy: %v", err)
	}
}
