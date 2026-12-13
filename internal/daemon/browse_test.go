package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/browse"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// TestBrowseAPI: GET /v1/browse lists folders and never the data folder;
// the path rules apply; the places leave the data folder out (contracts
// §32.1).
func TestBrowseAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", nil)
	dataDir, _ := filepath.EvalSymlinks(box.cfg.DataDir)
	parent := filepath.Dir(dataDir)
	box.d.browse.placeEnv = func() browse.PlaceEnv {
		return browse.PlaceEnv{GOOS: "linux", DataDir: box.cfg.DataDir, Stat: os.Stat,
			Glob: func(string) ([]string, error) { return []string{dataDir, parent}, nil }}
	}
	l, err := box.api.Browse(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		if e.Path == dataDir {
			t.Errorf("the data folder is listed: %+v", e)
		}
	}
	if _, err := box.api.Browse(ctx, dataDir); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("listing the data folder: %v", err)
	}
	if _, err := box.api.Browse(ctx, filepath.Join(dataDir, "state.json")); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("listing inside the data folder: %v", err)
	}
	for _, p := range []string{"relative", parent + "/", filepath.Join(parent, "missing-folder")} {
		if _, err := box.api.Browse(ctx, p); err == nil {
			t.Errorf("Browse(%q): no error", p)
		}
	}
	start, err := box.api.Browse(ctx, "")
	if err != nil || start.Path != "" || len(start.Entries) != 0 || start.Places == nil {
		t.Fatalf("start %+v, %v", start, err)
	}
	for _, p := range start.Places {
		if p.Path == dataDir {
			t.Errorf("the data folder is a place: %+v", start.Places)
		}
	}
}

// TestSizesAPI: GET /v1/sizes starts a count and reports it; a path in
// the data folder is an error entry; too many paths are refused.
func TestSizesAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", nil)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a"), make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	var rep localapi.SizeReport
	var err error
	for range 300 {
		if rep, err = box.api.Sizes(ctx, []string{src, box.cfg.DataDir}); err != nil {
			t.Fatal(err)
		}
		if rep.Sizes[0].State == localapi.SizeDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s := rep.Sizes[0]; s.State != localapi.SizeDone || s.Bytes != 1000 || s.Files != 1 {
		t.Errorf("size %+v", s)
	}
	if s := rep.Sizes[1]; s.State != localapi.SizeError {
		t.Errorf("the data folder: %+v", s)
	}
	if rep.FirstBackupS != 0 {
		t.Errorf("an estimate with no basis: %d", rep.FirstBackupS)
	}
	box.d.noteBackupSpeed(2_000_000_000, 20*time.Second) // 100 MB/s
	rep, _ = box.api.Sizes(ctx, []string{src})
	if rep.FirstBackupS != 1 {
		t.Errorf("estimate %d s, want 1", rep.FirstBackupS)
	}
	many := make([]string, localapi.MaxSizePaths+1)
	for i := range many {
		many[i] = src
	}
	if _, err := box.api.Sizes(ctx, many); !isStatus(err, http.StatusBadRequest) {
		t.Errorf("too many paths: %v", err)
	}
}

// TestPresetsAPI: the presets in order, on both roles (no Docker one on a
// Windows or macOS client), and the keep
// presets with Standard equal to a new set's default retention.
func TestPresetsAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	for _, b := range []*testBox{w.newBox("Home", nil), w.newBox("laptop", deviceConfig)} {
		l, err := b.api.Presets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, p := range l.What {
			ids = append(ids, p.ID)
			if p.Sources == nil || p.Excludes == nil {
				t.Errorf("preset %s has a null list", p.ID)
			}
		}
		want := localapi.PresetNames
		if b.d.isDevice() && (runtime.GOOS == "windows" || runtime.GOOS == "darwin") {
			// Docker Desktop's volumes are out of a client's reach there.
			want = slices.DeleteFunc(slices.Clone(want), func(n string) bool { return n == localapi.PresetDocker })
		}
		if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("presets %v", ids)
		}
	}
	def := state.DefaultRetention()
	std, _ := localapi.KeepPresetRetention(localapi.KeepStandard)
	if std != (localapi.SetRetention{KeepDaily: def.KeepDaily, KeepWeekly: def.KeepWeekly, KeepMonthly: def.KeepMonthly, KeepYearly: def.KeepYearly}) {
		t.Errorf("standard %+v, default %+v", std, def)
	}
}

// TestSpaceAPI: free space of the data folder's disk, and the suggested
// quota from the sets' repositories (contracts §32.3).
func TestSpaceAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", nil)
	box.d.doctorFree = func(string) (uint64, uint64, error) { return 5e9, 10e9, nil }
	sp, err := box.api.Space(ctx)
	if err != nil || sp.FreeBytes != 5e9 || sp.TotalBytes != 10e9 || sp.SuggestBytes != 0 {
		t.Fatalf("space %+v, %v", sp, err)
	}
	src := t.TempDir()
	label := "Photos"
	if _, err := box.api.CreateSet(ctx, localapi.SetRequest{Label: &label, Sources: &[]string{src}}); err != nil {
		t.Fatal(err)
	}
	if err := box.d.store.Update(func(s *state.State) error {
		s.Sets[0].Run.SizeBytes = 84e9
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sp, err = box.api.Space(ctx)
	if err != nil || sp.BackupsBytes != 84e9 || sp.SuggestBytes != 150e9 {
		t.Errorf("space %+v, %v; want 84 GB of backups and 150 GB suggested", sp, err)
	}
}

func isStatus(err error, status int) bool {
	var ae *localapi.APIError
	return errors.As(err, &ae) && ae.Status == status
}
