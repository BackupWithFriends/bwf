package mirror

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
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
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/"+victim) && r.Method == http.MethodGet {
			b, _ := os.ReadFile(filepath.Join(f.dir(), "index", victim))
			b[0] ^= 1
			w.Write(b)
			return true
		}
		return false
	}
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
