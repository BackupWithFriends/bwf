package mirror

// Fetch: bringing a set's copy home from a friend (contracts §22.8). It
// downloads, hash-checked, every object the friend lists that the target
// repository lacks, in the order keys, data, index, snapshots, so that the
// target is a valid repository after every file. It only reads from the
// friend (GET requests, no lock).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

// fetchTypes are the object types a fetch copies, in this order.
var fetchTypes = []string{"keys", "data", "index", "snapshots"}

// maxFetchNames bounds the names of one type kept from a listing.
const maxFetchNames = 4 << 20

// FetchConfig configures one fetch or merge.
type FetchConfig struct {
	// Dir is the target repository: the work directory of a first fetch
	// (<data>/sets/<id>/repo.fetch, created 0700 if needed, kept across
	// failures so that a later fetch resumes), or the local repository
	// for a merge.
	Dir string
	// RemoteURL is the friend's copy, "http://[addr]:8000/sets/<id>".
	RemoteURL string
	// Client reaches the friend through the tunnel.
	Client *http.Client
	// Merge: the target is an existing repository; the friend's config
	// must equal its config byte for byte (ErrConfigDiffers otherwise),
	// and the config is never written.
	Merge bool
	// Progress, if set, is called after each object.
	Progress func(files, bytes int64)
	Timeouts Timeouts

	// afterObject is a test hook: called after each object stored, with
	// the count so far; an error ends the fetch (an interrupt).
	afterObject func(n int64) error
}

// FetchResult is what a fetch did.
type FetchResult struct {
	// Files and Bytes are the objects downloaded and stored.
	Files int64
	Bytes int64
	// Snapshots counts the snapshot files among them.
	Snapshots int64
	// AlreadyThere counts objects the target already held.
	AlreadyThere int64
	// Damaged counts objects whose content or size did not match their
	// name or listing; they are not kept.
	Damaged int64
}

var (
	// ErrConfigDiffers: the friend's copy has another config than the
	// local repository (a re-initialised copy); it is not merged.
	ErrConfigDiffers = errors.New("the friend's copy has a different repository config")
	// ErrDamaged: objects of the friend's copy were damaged.
	ErrDamaged = errors.New("the friend's copy has damaged objects")
	// ErrNoRemote: the friend holds no copy of the set.
	ErrNoRemote = errors.New("the friend holds no copy of this set")
)

// Fetch copies the friend's copy into cfg.Dir. A transport error or a
// deadline ends it (the objects stored so far stay; a later fetch
// resumes). With damaged objects it returns ErrDamaged after copying the
// rest.
func Fetch(ctx context.Context, cfg FetchConfig) (FetchResult, error) {
	cfg.Timeouts = cfg.Timeouts.withDefaults()
	var res FetchResult
	if cfg.Client == nil || cfg.Dir == "" || cfg.RemoteURL == "" {
		return res, errors.New("mirror: incomplete fetch configuration")
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return res, err
	}
	// restic's layout: every type directory, data fanned out, locks.
	for _, typ := range append([]string{"locks"}, fetchTypes...) {
		if err := os.MkdirAll(filepath.Join(cfg.Dir, typ), 0o700); err != nil {
			return res, err
		}
	}
	for i := 0; i < 256; i++ {
		if err := os.MkdirAll(filepath.Join(cfg.Dir, "data", fmt.Sprintf("%02x", i)), 0o700); err != nil {
			return res, err
		}
	}
	r := &round{cfg: Config{RemoteURL: cfg.RemoteURL, Client: cfg.Client, Timeouts: cfg.Timeouts}}
	remote, status, err := r.getConfig(ctx)
	switch {
	case err != nil:
		return res, err
	case status == http.StatusNotFound:
		return res, ErrNoRemote
	case status != http.StatusOK:
		return res, &HTTPError{Op: "read the config", Status: status}
	}
	cfgPath := filepath.Join(cfg.Dir, "config")
	local, lerr := os.ReadFile(cfgPath)
	switch {
	case lerr == nil:
		if !bytes.Equal(local, remote) {
			return res, ErrConfigDiffers
		}
	case cfg.Merge || !errors.Is(lerr, fs.ErrNotExist):
		return res, fmt.Errorf("read the local config: %w", lerr)
	default:
		if err := writeAtomic(cfgPath, remote); err != nil {
			return res, err
		}
	}
	// What the target holds, listed as a round lists a local repository.
	r.cfg.LocalDir = cfg.Dir
	if err := r.listLocal(); err != nil {
		return res, err
	}
	var n int64
	for _, typ := range fetchTypes {
		have := map[string]bool{}
		for _, o := range r.local[typ] {
			have[o.name] = true
		}
		lst, err := listRemote(ctx, cfg.Client, cfg.RemoteURL, cfg.Timeouts.List, typ, have, maxFetchNames)
		if err != nil {
			return res, err
		}
		if lst.extraTotal > len(lst.extra) {
			return res, fmt.Errorf("list %s: the friend lists more than %d objects", typ, maxFetchNames)
		}
		res.AlreadyThere += int64(len(lst.kept))
		for name, size := range lst.extra {
			ok, err := fetchObject(ctx, cfg, typ, name, size)
			if err != nil {
				return res, err
			}
			if !ok {
				res.Damaged++
				continue
			}
			res.Files++
			res.Bytes += size
			if typ == "snapshots" {
				res.Snapshots++
			}
			n++
			if cfg.Progress != nil {
				cfg.Progress(res.Files, res.Bytes)
			}
			if cfg.afterObject != nil {
				if err := cfg.afterObject(n); err != nil {
					return res, err
				}
			}
		}
	}
	if res.Damaged > 0 {
		return res, ErrDamaged
	}
	return res, nil
}

// objectPath is where restic keeps object typ/name in a local repository.
func objectPath(dir, typ, name string) string {
	if typ == "data" {
		return filepath.Join(dir, typ, name[:2], name)
	}
	return filepath.Join(dir, typ, name)
}

// fetchObject downloads one object into <path>.tmp, checks its SHA-256
// against its name and its size against the listing, and renames it into
// place. It reports false for a damaged object (nothing is kept).
func fetchObject(ctx context.Context, cfg FetchConfig, typ, name string, size int64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeouts.transfer(size))
	defer cancel()
	op := "fetch " + typ + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.RemoteURL+"/"+typ+"/"+name, nil)
	if err != nil {
		return false, err
	}
	resp, err := cfg.Client.Do(req)
	if err != nil {
		return false, transportError(op, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false, nil // listed, but not served: damaged
	default:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false, &HTTPError{Op: op, Status: resp.StatusCode}
	}
	dst := objectPath(cfg.Dir, typ, name)
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	// One byte more than listed: a longer body is damage too.
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, size+1))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return false, transportError(op, err)
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != name {
		os.Remove(tmp)
		return false, nil
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, nil
}

// writeAtomic writes b to path through a temporary file and a rename.
func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
