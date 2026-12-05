// Package mirror copies a restic repository from a local directory to a
// friend's box over the restic REST protocol (contracts §19.10). It is
// how a box-run backup set reaches its friends: the local repository
// <data>/sets/<set_id>/repo is copied, file for file, to
// /sets/<set_id>/ on the friend's storage service.
//
// No password is involved: restic's files are encrypted, and a copy
// needs only their names (the SHA-256 of their content) and bytes. The
// friend never learns more than the set id, object names and ciphertext.
//
// A round:
//
//  1. lists the local repository in the order snapshots/, index/, data/,
//     keys/, config. restic writes packs, then indexes, then the
//     snapshot, so everything a listed snapshot needs is on disk when the
//     later listings run, even while a backup adds files. Only restic
//     object names count (64 lowercase hex characters, and "config");
//     restic's own in-progress files ("<64 hex>-tmp-<n>") and anything
//     else are ignored without being read;
//  2. reads the friend's config: it must be byte-identical to the local
//     one (it is never overwritten). A friend without the set gets
//     POST /?create=true and the config;
//  3. lists the friend's keys/, data/, index/ and snapshots/ (names and
//     sizes, filtered as above);
//  4. copies what the friend lacks in the order keys/, data/, index/,
//     snapshots/, at most Uploads at a time. Each file is hashed before
//     it is sent: a file whose SHA-256 does not match its name is local
//     corruption and is skipped (reported, never sent); a file that has
//     vanished since the listing is skipped silently.
//
// Stage barrier: a stage starts only when every file of the earlier
// stages is on the friend, or was skipped as local damage or as vanished.
// Any failed upload ends the round before the next stage. So the copy is
// a valid restic repository at every moment once its config and a key are
// there: an index is sent only after the packs it names, a snapshot only
// after the indexes of its trees. Extra packs that no index names yet
// (a round stopped in data/) are harmless to restic ("additional files",
// not an error). A pack skipped as locally damaged leaves the copy as
// damaged as the local repository, which restic check reports on both.
//
// Nothing is ever deleted on the friend (contracts §19.13): the copy only
// grows, also after the local repository was pruned.
package mirror

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Object types, in the local listing order and in the copy order.
var (
	listOrder = []string{"snapshots", "index", "data", "keys"}
	copyOrder = []string{"keys", "data", "index", "snapshots"}
)

// DefaultUploads is how many uploads run at once per destination. The
// friend allows 32 connections per partner, shared with bring-your-own
// restic (contracts §19.10).
const DefaultUploads = 2

// maxConfigSize matches the storing box's limit (storage.MaxConfigSize).
const maxConfigSize = 64 << 10

// maxListing bounds one remote listing's body: about 100 bytes per
// object, so this allows millions of objects.
const maxListing = 512 << 20

// mimeV2 is the REST protocol's version 2 listing (names and sizes).
const mimeV2 = "application/vnd.x.restic.rest.v2"

// ValidObjectName reports whether name is a restic object name: exactly
// 64 lowercase hex characters.
func ValidObjectName(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// Errors that end a round with a state the caller shows on the
// destination.
var (
	// ErrQuotaFull: the friend answered 507 (its quota for this box, or its
	// disk, is full).
	ErrQuotaFull = errors.New("the friend's box is full (507)")
	// ErrSetLimit: the friend refused to create the set (403): it already
	// stores the most sets it allows for this box.
	ErrSetLimit = errors.New("the friend's box refused a new backup set (403): it already holds the most sets it stores for this box")
	// ErrConfigMismatch: the friend holds a different config for this set
	// id; it is never overwritten.
	ErrConfigMismatch = errors.New("the friend holds a different repository config for this set")
	// ErrNoLocalRepo: the local repository has no config yet.
	ErrNoLocalRepo = errors.New("the local repository is not initialised yet")
)

// HTTPError is an unexpected answer from the friend.
type HTTPError struct {
	Op     string // "list data", "upload data/ab12...", ...
	Status int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s: HTTP %d %s", e.Op, e.Status, http.StatusText(e.Status))
}

// Config is one round's setup.
type Config struct {
	// LocalDir is the local repository directory.
	LocalDir string
	// RemoteURL is the set's URL on the friend's storage service, without
	// a trailing slash: "http://[fd..]:8000/sets/<set_id>".
	RemoteURL string
	// Client makes the requests (dialled through the tunnel).
	Client *http.Client
	// Uploads is how many uploads run at once; 0 means DefaultUploads.
	Uploads int
	// Known are the object names confirmed on the friend by earlier rounds
	// (Result.Present). One of them that is missing now and gets uploaded
	// again counts as repaired (the friend had lost it).
	Known map[string]bool
	// Progress, if set, is called with the objects still to upload after
	// the listings and after each upload.
	Progress func(filesBehind int, bytesBehind int64)
	// beforeRead, if set (tests), is called before a listed file is read.
	beforeRead func(rel string)
	// afterUpload, if set (tests), is called after each successful upload.
	afterUpload func(rel string)
}

// Result is what a round found and did.
type Result struct {
	// Listed and ListedBytes are the local objects (config included).
	Listed      int
	ListedBytes int64
	// Uploaded objects (and bytes); AlreadyThere counts uploads answered
	// 403 whose object the friend turned out to hold already.
	Uploaded      int
	UploadedBytes int64
	AlreadyThere  int
	// Repaired counts uploads of objects in Config.Known: the friend had
	// lost them.
	Repaired int
	// Corrupt lists local files (relative paths) whose content does not
	// match their name, or that could not be read: not sent.
	Corrupt []string
	// Vanished counts listed files gone when they were read.
	Vanished int
	// RemoteDamaged lists objects the friend holds with a size other than
	// the local one: its copy is damaged and cannot be replaced (an upload
	// over an existing object is refused) until deletion exists.
	RemoteDamaged []string
	// FilesBehind and BytesBehind are the local objects still not on the
	// friend at the end (corrupt ones excluded: they are never sent).
	FilesBehind int
	BytesBehind int64
	// NewestSnapshot is the newest local snapshot (by file time) on the
	// friend, and NewestSnapshotAt its local file time; "" and zero if
	// none.
	NewestSnapshot   string
	NewestSnapshotAt time.Time
	// Complete: the round ended without an error and the friend holds
	// every local object (nothing behind, nothing corrupt).
	Complete bool
	// Present are the object names confirmed on the friend: pass them as
	// Config.Known to the next round.
	Present map[string]bool
}

// object is one listed local file.
type object struct {
	typ   string // "data", "index", ...; "" for config
	name  string
	rel   string // path relative to the repository
	size  int64
	mtime time.Time
}

// Round runs one mirror round (see the package comment). The caller holds
// the set's shared lock, so that no local prune deletes a listed file.
// It returns the result so far together with any error.
func Round(ctx context.Context, cfg Config) (Result, error) {
	m := &round{cfg: cfg, res: Result{Present: map[string]bool{}}}
	if m.cfg.Uploads <= 0 {
		m.cfg.Uploads = DefaultUploads
	}
	err := m.run(ctx)
	m.finish(err)
	return m.res, err
}

type round struct {
	cfg    Config
	res    Result
	local  map[string][]object // by type
	config []byte
	remote map[string]map[string]int64 // type -> name -> size

	mu      sync.Mutex
	pending map[string]object // still to upload, by name
}

func (m *round) run(ctx context.Context) error {
	if err := m.listLocal(); err != nil {
		return err
	}
	if err := m.ensureRemote(ctx); err != nil {
		return err
	}
	m.remote = map[string]map[string]int64{}
	for _, typ := range copyOrder {
		l, err := m.listRemote(ctx, typ)
		if err != nil {
			return err
		}
		m.remote[typ] = l
	}
	// What the friend lacks, and what it holds with the wrong size.
	m.pending = map[string]object{}
	for _, typ := range copyOrder {
		for _, o := range m.local[typ] {
			size, ok := m.remote[typ][o.name]
			switch {
			case !ok:
				m.pending[o.name] = o
			case size != o.size:
				m.res.RemoteDamaged = append(m.res.RemoteDamaged, o.rel)
				m.res.Present[o.name] = true
			default:
				m.res.Present[o.name] = true
			}
		}
	}
	m.progress()
	for _, typ := range copyOrder {
		if err := m.copyStage(ctx, typ); err != nil {
			return err
		}
	}
	return nil
}

// listLocal lists the local repository in the contract's order.
func (m *round) listLocal() error {
	m.local = map[string][]object{}
	for _, typ := range listOrder {
		dir := filepath.Join(m.cfg.LocalDir, typ)
		var objs []object
		if typ == "data" {
			subs, err := os.ReadDir(dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("list the local %s/: %w", typ, err)
			}
			for _, sub := range subs {
				if !sub.IsDir() || len(sub.Name()) != 2 {
					continue
				}
				l, err := listDir(filepath.Join(dir, sub.Name()), typ, "data/"+sub.Name()+"/")
				if err != nil {
					return err
				}
				// A pack lives in the directory of its first two hex
				// digits; one elsewhere is not restic's.
				for _, o := range l {
					if strings.HasPrefix(o.name, sub.Name()) {
						objs = append(objs, o)
					}
				}
			}
		} else {
			l, err := listDir(dir, typ, typ+"/")
			if err != nil {
				return err
			}
			objs = l
		}
		m.local[typ] = objs
		for _, o := range objs {
			m.res.Listed++
			m.res.ListedBytes += o.size
		}
	}
	cfg, err := os.ReadFile(filepath.Join(m.cfg.LocalDir, "config"))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoLocalRepo
	}
	if err != nil {
		return fmt.Errorf("read the local config: %w", err)
	}
	if len(cfg) == 0 || len(cfg) > maxConfigSize {
		return fmt.Errorf("the local config has an unexpected size (%d bytes)", len(cfg))
	}
	m.config = cfg
	m.res.Listed++
	m.res.ListedBytes += int64(len(cfg))
	return nil
}

// listDir lists the restic objects in one directory (not recursively).
// A missing directory is empty; entries that vanish meanwhile are
// skipped.
func listDir(dir, typ, prefix string) ([]object, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the local %s: %w", strings.TrimSuffix(prefix, "/"), err)
	}
	var out []object
	for _, e := range ents {
		if !e.Type().IsRegular() || !ValidObjectName(e.Name()) {
			continue // restic's in-progress files and anything else
		}
		fi, err := e.Info()
		if err != nil {
			continue // vanished
		}
		out = append(out, object{typ: typ, name: e.Name(), rel: prefix + e.Name(), size: fi.Size(), mtime: fi.ModTime()})
	}
	return out, nil
}

// ensureRemote makes sure the friend holds the set with the local config.
func (m *round) ensureRemote(ctx context.Context) error {
	remote, status, err := m.getConfig(ctx)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		if string(remote) != string(m.config) {
			return ErrConfigMismatch
		}
		m.res.Present["config"] = true
		return nil
	case http.StatusNotFound:
	default:
		return &HTTPError{Op: "read the config", Status: status}
	}
	// The set (or its config) is not there yet: create it, then send the
	// config.
	resp, err := m.do(ctx, http.MethodPost, m.cfg.RemoteURL+"/?create=true", nil, 0, nil)
	if err != nil {
		return err
	}
	switch resp {
	case http.StatusOK:
	case http.StatusForbidden:
		return ErrSetLimit
	case http.StatusInsufficientStorage:
		return ErrQuotaFull
	default:
		return &HTTPError{Op: "create the set", Status: resp}
	}
	resp, err = m.do(ctx, http.MethodPost, m.cfg.RemoteURL+"/config", strings.NewReader(string(m.config)), int64(len(m.config)), nil)
	if err != nil {
		return err
	}
	switch resp {
	case http.StatusOK:
		m.res.Uploaded++
		m.res.UploadedBytes += int64(len(m.config))
		m.res.Present["config"] = true
		return nil
	case http.StatusForbidden:
		// A config appeared meanwhile (another round, or a set limit):
		// compare it.
		remote, status, err := m.getConfig(ctx)
		if err != nil {
			return err
		}
		if status == http.StatusNotFound {
			return ErrSetLimit
		}
		if status != http.StatusOK {
			return &HTTPError{Op: "read the config", Status: status}
		}
		if string(remote) != string(m.config) {
			return ErrConfigMismatch
		}
		m.res.Present["config"] = true
		return nil
	case http.StatusInsufficientStorage:
		return ErrQuotaFull
	}
	return &HTTPError{Op: "upload the config", Status: resp}
}

// getConfig reads the friend's config: its bytes and the HTTP status.
func (m *round) getConfig(ctx context.Context) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.cfg.RemoteURL+"/config", nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := m.cfg.Client.Do(req)
	if err != nil {
		return nil, 0, transportError("read the config", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigSize+1))
	if err != nil {
		return nil, 0, transportError("read the config", err)
	}
	return b, http.StatusOK, nil
}

// listRemote lists one object type on the friend: names and sizes of the
// restic objects (anything else, such as rest-server's temporary files,
// is ignored). A missing directory is an empty list.
func (m *round) listRemote(ctx context.Context, typ string) (map[string]int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.cfg.RemoteURL+"/"+typ+"/", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", mimeV2)
	resp, err := m.cfg.Client.Do(req)
	if err != nil {
		return nil, transportError("list "+typ, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return map[string]int64{}, nil
	default:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, &HTTPError{Op: "list " + typ, Status: resp.StatusCode}
	}
	var entries []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxListing))
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("list %s: unexpected answer from the friend: %w", typ, err)
	}
	out := make(map[string]int64, len(entries))
	for _, e := range entries {
		if ValidObjectName(e.Name) {
			out[e.Name] = e.Size
		}
	}
	return out, nil
}

// copyStage uploads the missing objects of one type, at most Uploads at
// a time. Any upload error stops the stage (and so the round): the next
// stage must not start while an earlier object is missing.
func (m *round) copyStage(ctx context.Context, typ string) error {
	var todo []object
	for _, o := range m.local[typ] {
		if _, ok := m.pending[o.name]; ok {
			todo = append(todo, o)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	// Small objects first is not needed; keep the listing order (stable)
	// but sorted by name so that runs are reproducible.
	slices.SortFunc(todo, func(a, b object) int { return strings.Compare(a.name, b.name) })
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	work := make(chan object)
	var wg sync.WaitGroup
	for range min(m.cfg.Uploads, len(todo)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range work {
				if err := m.copyOne(sctx, o); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
feed:
	for _, o := range todo {
		select {
		case work <- o:
		case <-sctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait() // the barrier: every upload of this stage has ended
	if err := context.Cause(sctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return ctx.Err()
}

// copyOne hashes one local object and uploads it.
func (m *round) copyOne(ctx context.Context, o object) error {
	if ctx.Err() != nil {
		return nil // the stage is stopping
	}
	if m.cfg.beforeRead != nil {
		m.cfg.beforeRead(o.rel)
	}
	path := filepath.Join(m.cfg.LocalDir, filepath.FromSlash(o.rel))
	ok, size, err := hashMatches(path, o.name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		m.done(o, func(r *Result) { r.Vanished++ })
		return nil
	case err != nil || !ok:
		m.done(o, func(r *Result) { r.Corrupt = append(r.Corrupt, o.rel) })
		return nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		m.done(o, func(r *Result) { r.Vanished++ })
		return nil
	}
	if err != nil {
		m.done(o, func(r *Result) { r.Corrupt = append(r.Corrupt, o.rel) })
		return nil
	}
	defer f.Close()
	url := m.cfg.RemoteURL + "/" + o.typ + "/" + o.name
	status, err := m.do(ctx, http.MethodPost, url, f, size, nil)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		m.done(o, func(r *Result) {
			r.Uploaded++
			r.UploadedBytes += size
			if m.cfg.Known[o.name] {
				r.Repaired++
			}
			r.Present[o.name] = true
		})
		if m.cfg.afterUpload != nil {
			m.cfg.afterUpload(o.rel)
		}
		return nil
	case http.StatusForbidden:
		// Append-only refuses an upload over an existing object: confirm
		// that the friend has this one, with this size.
		var length int64 = -1
		st, err := m.do(ctx, http.MethodHead, url, nil, 0, &length)
		if err != nil {
			return err
		}
		if st == http.StatusOK && length == size {
			m.done(o, func(r *Result) { r.AlreadyThere++; r.Present[o.name] = true })
			return nil
		}
		if st == http.StatusOK {
			m.done(o, func(r *Result) {
				r.RemoteDamaged = append(r.RemoteDamaged, o.rel)
				r.Present[o.name] = true
			})
			return nil
		}
		return &HTTPError{Op: "upload " + o.rel, Status: status}
	case http.StatusInsufficientStorage:
		return ErrQuotaFull
	}
	return &HTTPError{Op: "upload " + o.rel, Status: status}
}

// done removes o from the objects to upload and records the outcome.
func (m *round) done(o object, record func(*Result)) {
	m.mu.Lock()
	delete(m.pending, o.name)
	record(&m.res)
	m.mu.Unlock()
	m.progress()
}

// progress reports what is still to upload.
func (m *round) progress() {
	if m.cfg.Progress == nil {
		return
	}
	m.mu.Lock()
	n, b := len(m.pending), int64(0)
	for _, o := range m.pending {
		b += o.size
	}
	m.mu.Unlock()
	m.cfg.Progress(n, b)
}

// finish fills in the summary fields.
func (m *round) finish(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := &m.res
	slices.Sort(r.Corrupt)
	slices.Sort(r.RemoteDamaged)
	if m.local == nil {
		return
	}
	r.FilesBehind, r.BytesBehind = 0, 0
	if m.pending == nil {
		// The round stopped before the friend was listed: everything
		// local but what is confirmed counts as behind.
		for _, typ := range copyOrder {
			for _, o := range m.local[typ] {
				if !r.Present[o.name] {
					r.FilesBehind++
					r.BytesBehind += o.size
				}
			}
		}
		if !r.Present["config"] && m.config != nil {
			r.FilesBehind++
			r.BytesBehind += int64(len(m.config))
		}
	} else {
		for _, o := range m.pending {
			r.FilesBehind++
			r.BytesBehind += o.size
		}
	}
	for _, o := range m.local["snapshots"] {
		if r.Present[o.name] && o.mtime.After(r.NewestSnapshotAt) {
			r.NewestSnapshot, r.NewestSnapshotAt = o.name, o.mtime
		}
	}
	r.Complete = err == nil && r.FilesBehind == 0 && len(r.Corrupt) == 0
}

// do sends one request with an optional body of the given length, reads
// and discards the answer, and returns its status. For HEAD, length (if
// not nil) receives the Content-Length.
func (m *round) do(ctx context.Context, method, url string, body io.Reader, size int64, length *int64) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/octet-stream")
		if size == 0 {
			req.Body = http.NoBody
		}
	}
	resp, err := m.cfg.Client.Do(req)
	if err != nil {
		return 0, transportError(strings.ToLower(method)+" "+strings.TrimPrefix(url, m.cfg.RemoteURL), err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if length != nil {
		*length = resp.ContentLength
	}
	return resp.StatusCode, nil
}

// transportError wraps a failed request (no answer from the friend).
func transportError(op string, err error) error {
	return fmt.Errorf("%s: %w", op, err)
}

// hashMatches reports whether the file's SHA-256 is name, and its size.
func hashMatches(path, name string) (bool, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return false, n, err
	}
	return hex.EncodeToString(h.Sum(nil)) == name, n, nil
}
