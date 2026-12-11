package daemon

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/backupwithfriends/bwf/internal/browse"
	"github.com/backupwithfriends/bwf/internal/diskfree"
	"github.com/backupwithfriends/bwf/internal/folders"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The folder picker, folder sizes, presets and disk space (contracts
// §32): GET /v1/browse, /v1/sizes, /v1/presets and /v1/space, on both
// roles. They read folder names, counts and sizes only, never a file's
// contents, and never anything in the data folder.

// browseState is the daemon's part of §32.
type browseState struct {
	once  sync.Once
	sizer *browse.Sizer
	// rate is a server's backup speed in bytes a second, from the last
	// backup this bwfd ran that added at least rateMinBytes; 0: none.
	rate atomic.Uint64
	// places replaces browse.RealPlaceEnv in tests.
	placeEnv func() browse.PlaceEnv
}

// rateMinBytes and rateMinTime: a backup smaller or shorter says nothing
// about the speed of a first backup.
const (
	rateMinBytes = 1_000_000_000
	rateMinTime  = 10 * time.Second
)

func (d *Daemon) browseRules() browse.Rules { return browse.Rules{DataDir: d.cfg.DataDir} }

// sizer returns the folder counter, made on first use; its counts stop
// with the daemon.
func (d *Daemon) sizer() *browse.Sizer {
	d.browse.once.Do(func() {
		ctx := d.runCtx
		if ctx == nil {
			ctx = context.Background()
		}
		d.browse.sizer = browse.NewSizer(ctx, d.browseRules(), func(f func()) {
			if !d.spawn(f) {
				go f() // stopping: the count ends at once on the cancelled context
			}
		})
	})
	return d.browse.sizer
}

func (d *Daemon) placeEnv() browse.PlaceEnv {
	if d.browse.placeEnv != nil {
		return d.browse.placeEnv()
	}
	return browse.RealPlaceEnv(d.cfg.DataDir, d.isDevice(), d.cfg.SystemInstall, folders.RealEnv().Known)
}

func (d *Daemon) places() []localapi.BrowsePlace {
	out := []localapi.BrowsePlace{}
	for _, p := range browse.Places(d.placeEnv()) {
		out = append(out, localapi.BrowsePlace{Path: p.Path, Label: p.Label})
	}
	return out
}

// handleBrowse is GET /v1/browse?path=P.
func (d *Daemon) handleBrowse(_ http.ResponseWriter, r *http.Request) (any, error) {
	out := localapi.BrowseListing{Entries: []localapi.BrowseEntry{}, Places: d.places()}
	p := r.URL.Query().Get("path")
	if p == "" {
		return out, nil
	}
	l, err := browse.List(p, d.browseRules())
	if err != nil {
		return nil, browseError(err)
	}
	out.Path, out.Parent, out.Files, out.Truncated = l.Path, l.Parent, l.Files, l.Truncated
	for _, e := range l.Entries {
		out.Entries = append(out.Entries, localapi.BrowseEntry{Name: e.Name, Path: e.Path, Link: e.Link,
			Selectable: e.Selectable, HoldsData: e.HoldsData})
	}
	return out, nil
}

// browseError maps a listing error to the API's: the path rules and the
// data and system folders are 400, a missing folder 404.
func browseError(err error) error {
	switch {
	case errors.Is(err, browse.ErrInvalid):
		return badRequest("path: " + errors.Unwrap(err).Error())
	case errors.Is(err, browse.ErrDataDir), errors.Is(err, browse.ErrSystem), errors.Is(err, browse.ErrNotDir):
		return badRequest("path: " + err.Error())
	case errors.Is(err, fs.ErrNotExist):
		return notFound("path: no such folder")
	case errors.Is(err, fs.ErrPermission):
		return badRequest("path: bwf may not read this folder")
	}
	return badRequest("path: " + err.Error())
}

// handleSizes is GET /v1/sizes?path=P&path=Q: what is known of each
// folder's size, starting the counts that are not running or recent.
func (d *Daemon) handleSizes(_ http.ResponseWriter, r *http.Request) (any, error) {
	paths := r.URL.Query()["path"]
	if len(paths) == 0 || len(paths) > localapi.MaxSizePaths {
		return nil, badRequest("path: give 1 to 64 folders")
	}
	sz := d.sizer()
	out := localapi.SizeReport{Sizes: []localapi.FolderSize{}}
	var all []browse.Size
	for _, p := range paths {
		s := sz.Get(p)
		all = append(all, s)
		out.Sizes = append(out.Sizes, localapi.FolderSize{Path: p, State: s.State, Bytes: s.Bytes, Files: s.Files, Error: s.Err})
	}
	t := browse.Sum(all)
	out.Total = localapi.FolderSize{State: t.State, Bytes: t.Bytes, Files: t.Files}
	if rate := d.backupRate(); rate > 0 && t.State == browse.SizeDone && t.Bytes > 0 {
		out.FirstBackupS = int64(t.Bytes/rate) + 1
	}
	return out, nil
}

// noteBackupSpeed records a server backup's speed when it is a basis for
// estimates (contracts §32.3).
func (d *Daemon) noteBackupSpeed(added int64, took time.Duration) {
	if added >= rateMinBytes && took >= rateMinTime {
		d.browse.rate.Store(uint64(float64(added) / took.Seconds()))
	}
}

// backupRate is the speed of a large backup this computer ran, in bytes
// a second; 0 when there is none. A server keeps it in memory; a client
// reads its history.
func (d *Daemon) backupRate() uint64 {
	st := d.store.Get()
	if st.IsDevice() && st.Device != nil {
		for _, h := range st.Device.History {
			took := h.EndedAt.Sub(h.StartedAt)
			if h.BytesAdded >= rateMinBytes && took >= rateMinTime && (h.Result == "ok" || h.Result == "warning") {
				return uint64(float64(h.BytesAdded) / took.Seconds())
			}
		}
		return 0
	}
	return d.browse.rate.Load()
}

// handlePresets is GET /v1/presets: the presets of what to back up, as
// found on this computer, and the presets of how long to keep.
func (d *Daemon) handlePresets(_ http.ResponseWriter, _ *http.Request) (any, error) {
	device := d.isDevice()
	var places []string
	if !device {
		for _, p := range browse.Places(d.placeEnv()) {
			places = append(places, p.Path)
		}
	}
	out := localapi.PresetList{What: []localapi.FolderPreset{}, Keep: localapi.KeepPresets}
	for _, p := range folders.Presets(runtime.GOOS, device, folders.RealPresetEnv(places, d.cfg.DataDir, d.cfg.SystemInstall)) {
		out.What = append(out.What, localapi.FolderPreset{ID: p.ID, Name: p.Name, Sources: nonNilStrings(p.Sources),
			Excludes: nonNilStrings(p.Excludes), Note: p.Note})
	}
	return out, nil
}

// handleSpace is GET /v1/space: the data folder's disk, and on a server
// the size of its backups and the space to ask a friend for.
func (d *Daemon) handleSpace(_ http.ResponseWriter, _ *http.Request) (any, error) {
	var out localapi.Space
	free := d.doctorFree
	if free == nil {
		free = diskfree.Free
	}
	f, t, err := free(d.cfg.DataDir)
	if err != nil {
		out.FreeError = err.Error()
	} else {
		out.FreeBytes, out.TotalBytes = f, t
	}
	st := d.store.Get()
	if st.IsDevice() {
		return out, nil
	}
	sz := d.sizer()
	for _, b := range st.Sets {
		if b.Run.SizeBytes > 0 || b.IsDeviceSet() {
			out.BackupsBytes += b.Run.SizeBytes
			continue
		}
		// A set that has not run: its folders.
		for _, p := range b.Sources {
			s := sz.Get(p)
			out.BackupsBytes += s.Bytes
			out.Counting = out.Counting || s.State == browse.SizeCounting
		}
	}
	out.SuggestBytes = localapi.SuggestQuota(out.BackupsBytes)
	return out, nil
}
