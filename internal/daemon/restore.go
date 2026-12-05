package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/bwf/bwf/internal/household"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/restic"
	"github.com/bwf/bwf/internal/state"
)

// Restore and household recovery (contracts §19.12).
//
// Reads from a friend go through the pairing's forwarder
// (rest:http://<forwarder>/sets/<id>/) with restic's --no-lock: they
// write nothing on the friend's box, not even a lock file, so they also
// work on a friend whose quota is full, and the copy stays exactly as it
// was. Reads from the local repository hold the set's op lock (one restic
// per repository).

// maxRestoreJobs bounds the finished restore jobs kept in memory.
const maxRestoreJobs = 20

// restoreState holds the restore jobs (in memory only).
type restoreState struct {
	mu   sync.Mutex
	jobs []*localapi.RestoreJob // oldest first
}

// running returns the running job, if any.
func (r *restoreState) running() *localapi.RestoreJob {
	for _, j := range r.jobs {
		if j.State == localapi.RestoreRunning {
			return j
		}
	}
	return nil
}

// friendRepo returns the restic repository of set id on pairing p's box,
// through the forwarder, read-only, with the derived password. It fails
// when the friend is not connected.
func (d *Daemon) friendRepo(st *state.State, p *state.Pairing, id string) (restic.Repo, error) {
	m := d.managerFor(p.ID)
	if m == nil || !m.storageReady() {
		return restic.Repo{}, conflict(fmt.Sprintf("%s is not connected now; try again when it is", partnerName(*p)))
	}
	ap, ferr := m.forwarderState()
	if !ap.IsValid() {
		if ferr == "" {
			ferr = "the forwarder is not listening"
		}
		return restic.Repo{}, conflict(fmt.Sprintf("cannot reach %s's box: %s", partnerName(*p), ferr))
	}
	repo, err := d.setRepo(st, id)
	if err != nil {
		return restic.Repo{}, conflict("this box has no household key: " + err.Error())
	}
	repo.URL = setRepoURL(repoURL(ap), id)
	repo.NoLock = true
	return repo, nil
}

// fromRef resolves the "from" of a snapshot list or restore: "" or
// "local", or a partner reference that is one of the set's destinations
// (or that reports holding the set).
func fromRef(st *state.State, b *state.BackupSet, from string) (*state.Pairing, error) {
	if from == "" || strings.EqualFold(from, "local") {
		return nil, nil
	}
	p, err := findPartner(st, from)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == http.StatusNotFound {
			return nil, badRequest("from: " + ae.msg + ` (use "local" or a friend)`)
		}
		return nil, err
	}
	return p, nil
}

// handleSnapshots is GET /v1/sets/{ref}/snapshots?from=local|<partner>.
func (d *Daemon) handleSnapshots(_ http.ResponseWriter, r *http.Request) (any, error) {
	st := d.store.Get()
	b, err := findSet(st, r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	p, err := fromRef(st, b, r.URL.Query().Get("from"))
	if err != nil {
		return nil, err
	}
	rr, err := d.resticFor(r.Context())
	if err != nil {
		return nil, conflict("restic is not available: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(r.Context(), resticTimeout)
	defer cancel()
	out := localapi.SnapshotList{From: "local", Snapshots: []localapi.SnapshotInfo{}}
	var snaps []restic.Snapshot
	if p == nil {
		repo, err := d.setRepo(st, b.ID)
		if err != nil {
			return nil, conflict("this box has no household key: " + err.Error())
		}
		if _, err := os.Stat(filepath.Join(repo.URL, "config")); err != nil {
			return out, nil // no backup yet
		}
		repo.NoLock = true
		l := d.live(b.ID)
		if !l.op.TryLock() {
			return nil, conflict("the set is busy (a backup, retention or check is running); try again when it has ended")
		}
		snaps, err = rr.Snapshots(ctx, repo)
		l.op.Unlock()
		if err != nil {
			return nil, conflict(err.Error())
		}
	} else {
		out.From = partnerName(*p)
		repo, err := d.friendRepo(st, p, b.ID)
		if err != nil {
			return nil, err
		}
		if snaps, err = rr.Snapshots(ctx, repo); err != nil {
			return nil, conflict(fmt.Sprintf("reading the copy on %s: %v", out.From, err))
		}
	}
	for _, s := range snaps {
		out.Snapshots = append(out.Snapshots, localapi.SnapshotInfo{
			ID: s.ID, Time: s.Time, Paths: nonNilStrings(s.Paths), TagsLabel: labelFromTags(s.Tags),
		})
	}
	return out, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// checkTarget checks a restore target (§19.12): absolute, not existing
// or an empty directory, and not inside the data directory.
func (d *Daemon) checkTarget(target string) (string, error) {
	if target == "" {
		return "", badRequest("target: give the directory to restore into")
	}
	if !filepath.IsAbs(target) {
		return "", badRequest("target: must be an absolute path")
	}
	target = filepath.Clean(target)
	data, err := filepath.Abs(d.cfg.DataDir)
	if err != nil {
		return "", err
	}
	datas := []string{data}
	if real, err := filepath.EvalSymlinks(data); err == nil && real != data {
		datas = append(datas, real)
	}
	// Resolve the longest existing ancestor, so a symlink cannot lead
	// into the data directory.
	resolved := target
	for dir, rest := target, ""; ; {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			resolved = filepath.Join(real, rest)
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
	for _, t := range []string{target, resolved} {
		for _, data := range datas {
			if t == data || strings.HasPrefix(t, data+string(filepath.Separator)) {
				return "", badRequest("target: must not be inside bwf's data directory")
			}
		}
	}
	fi, err := os.Stat(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return target, nil
	case err != nil:
		return "", badRequest("target: " + err.Error())
	case !fi.IsDir():
		return "", badRequest("target: exists and is not a directory")
	}
	ents, err := os.ReadDir(target)
	if err != nil {
		return "", badRequest("target: " + err.Error())
	}
	if len(ents) > 0 {
		return "", badRequest("target: the directory is not empty; restore into a new or empty directory")
	}
	return target, nil
}

// validSnapshotRef: "latest" or a (short or full) snapshot id.
func validSnapshotRef(s string) bool {
	if s == "latest" {
		return true
	}
	return len(s) >= 8 && len(s) <= 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// handleRestore is POST /v1/sets/{ref}/restore: it starts a restore job
// (one at a time per box).
func (d *Daemon) handleRestore(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.RestoreRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	st := d.store.Get()
	b, err := findSet(st, r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	p, err := fromRef(st, b, req.From)
	if err != nil {
		return nil, err
	}
	if req.Snapshot == "" {
		req.Snapshot = "latest"
	}
	if !validSnapshotRef(req.Snapshot) {
		return nil, badRequest(`snapshot: give "latest" or a snapshot id`)
	}
	target, err := d.checkTarget(req.Target)
	if err != nil {
		return nil, err
	}
	for _, inc := range req.Include {
		if !filepath.IsAbs(inc) {
			return nil, badRequest("include: give absolute paths, as in the snapshot")
		}
	}
	rr, err := d.resticFor(r.Context())
	if err != nil {
		return nil, conflict("restic is not available: " + err.Error())
	}
	var repo restic.Repo
	from := "local"
	if p == nil {
		if repo, err = d.setRepo(st, b.ID); err != nil {
			return nil, conflict("this box has no household key: " + err.Error())
		}
		if _, err := os.Stat(filepath.Join(repo.URL, "config")); err != nil {
			return nil, conflict(fmt.Sprintf("%q has no local backup yet", b.Label))
		}
	} else {
		from = partnerName(*p)
		if repo, err = d.friendRepo(st, p, b.ID); err != nil {
			return nil, err
		}
	}
	id, err := state.NewID()
	if err != nil {
		return nil, err
	}
	job := &localapi.RestoreJob{
		ID: id, SetID: b.ID, From: from, Snapshot: req.Snapshot, Target: target,
		State: localapi.RestoreRunning, StartedAt: d.now().UTC(),
	}
	d.restores.mu.Lock()
	if j := d.restores.running(); j != nil {
		d.restores.mu.Unlock()
		return nil, conflict("a restore is already running (" + j.ID + "); one at a time")
	}
	d.restores.jobs = append(d.restores.jobs, job)
	if n := len(d.restores.jobs) - maxRestoreJobs; n > 0 {
		d.restores.jobs = slices.Delete(d.restores.jobs, 0, n)
	}
	out := *job
	d.restores.mu.Unlock()

	includes := make([]string, 0, len(req.Include))
	for _, inc := range req.Include {
		includes = append(includes, restic.EscapePattern(filepath.Clean(inc)))
	}
	label, setID, local := b.Label, b.ID, p == nil
	d.log.Info("restore started", "set_id", setID, "label", label, "from", from, "snapshot", req.Snapshot, "target", target)
	d.event(evRestore, "", "", "Restoring %q (snapshot %s) from %s into %s.", label, req.Snapshot, from, target)
	started := d.spawn(func() {
		ctx := d.runCtx
		var err error
		if local {
			l := d.live(setID)
			l.op.Lock()
			err = rr.Restore(ctx, repo, req.Snapshot, target, includes)
			l.op.Unlock()
		} else {
			err = rr.Restore(ctx, repo, req.Snapshot, target, includes)
		}
		files, bytes := treeSize(target)
		d.restores.mu.Lock()
		job.EndedAt, job.Files, job.Bytes = d.now().UTC(), files, bytes
		if err != nil {
			job.State, job.Error = localapi.RestoreFailed, err.Error()
			if ctx.Err() != nil {
				job.Error = "interrupted: bwfd stopped"
			}
		} else {
			job.State = localapi.RestoreDone
		}
		d.restores.mu.Unlock()
		if err != nil {
			d.log.Warn("restore failed", "set_id", setID, "label", label, "from", from, "err", err)
			d.event(evRestore, "", "", "Restoring %q from %s failed: %v", label, from, err)
			return
		}
		d.log.Info("restore done", "set_id", setID, "label", label, "from", from, "files", files, "bytes", bytes)
		d.event(evRestore, "", "", "Restored %q from %s into %s (%d files).", label, from, target, files)
	})
	if !started {
		d.restores.mu.Lock()
		job.State, job.Error, job.EndedAt = localapi.RestoreFailed, "bwfd is stopping", d.now().UTC()
		d.restores.mu.Unlock()
		return nil, conflict("bwfd is stopping")
	}
	return out, nil
}

// treeSize counts the regular files under dir and their bytes.
func treeSize(dir string) (files, bytes int64) {
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				files++
				bytes += fi.Size()
			}
		}
		return nil
	})
	return files, bytes
}

// handleRestoreStatus is GET /v1/restores/{id}.
func (d *Daemon) handleRestoreStatus(_ http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	d.restores.mu.Lock()
	defer d.restores.mu.Unlock()
	for _, j := range d.restores.jobs {
		if j.ID == id {
			return *j, nil
		}
	}
	return nil, notFound("no restore job " + id)
}

// ---- Household recovery

// handleRecoveryImport is POST /v1/recovery/import: the household key
// from the 42 words of the recovery sheet. 409 if the box has a key or a
// set; 400 with the positions and rows of a wrong sheet (never words).
func (d *Daemon) handleRecoveryImport(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.RecoveryImportRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	st := d.store.Get()
	if !st.Recovery.HouseholdKey.IsZero() {
		return nil, conflict("this box already has a household key; it is never replaced")
	}
	if len(st.Sets) > 0 {
		return nil, conflict("this box already has backup sets; a household key can only be imported before any set exists")
	}
	key, miscopied, err := household.ParseSheet(req.Words)
	var notice string
	if err != nil {
		var se *household.SheetError
		if !errors.As(err, &se) || !se.FinalMismatch || len(se.Unknown) > 0 || len(se.BadRows) > 0 || key.IsZero() {
			return nil, badRequest(err.Error())
		}
		// Every row checks but the final words do not: most likely word
		// 41 or 42 was copied wrong. Try the key on a friend's copy.
		ok, terr := d.tryKey(r.Context(), st, key)
		if !ok {
			msg := err.Error()
			if terr != nil {
				msg += " (" + terr.Error() + ")"
			}
			return nil, badRequest(msg)
		}
		notice = fmt.Sprintf("The key opens your backups on a friend's box, so it is right: word %d or %d of your sheet was copied wrong. Print a new sheet with bwf recovery show.",
			household.SheetWords-1, household.SheetWords)
	} else if len(miscopied) > 0 {
		pos := make([]string, len(miscopied))
		for i, p := range miscopied {
			pos[i] = fmt.Sprint(p)
		}
		notice = fmt.Sprintf("The key is right, but the check word at position %s of your sheet was copied wrong. Print a new sheet with bwf recovery show.", strings.Join(pos, ", "))
	}
	now := d.now().UTC()
	err = d.store.Update(func(s *state.State) error {
		if !s.Recovery.HouseholdKey.IsZero() || len(s.Sets) > 0 {
			return conflict("this box got a household key or a backup set meanwhile")
		}
		s.Recovery = state.Recovery{HouseholdKey: key.Secret(), CreatedAt: now, SheetConfirmedAt: now}
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.log.Info("household key imported from the recovery sheet")
	d.event(evRecovery, "", "", "The household key was imported from the recovery sheet.")
	out := recoveryStatus(d.store.Get())
	out.Miscopied, out.Notice = miscopied, notice
	return out, nil
}

// tryKey tests a key against the set repositories partners report for
// this box: true if restic opens one of them with the derived password.
func (d *Daemon) tryKey(ctx context.Context, st *state.State, key household.Key) (bool, error) {
	rr, err := d.resticFor(ctx)
	if err != nil {
		return false, errors.New("restic is not available to test the key")
	}
	var lastErr error
	for i := range st.Pairings {
		p := &st.Pairings[i]
		for _, id := range d.reportedSets()[p.ID] {
			repo, err := d.friendRepo(st, p, id)
			if err != nil {
				lastErr = err
				continue
			}
			pw, err := household.SetPassword(key, id)
			if err != nil {
				continue
			}
			repo.Password = pw
			c, cancel := context.WithTimeout(ctx, resticTimeout)
			_, err = rr.Snapshots(c, repo)
			cancel()
			if err == nil {
				return true, nil
			}
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no friend holds a backup set of this box to test the key on")
	}
	return false, lastErr
}

// remoteSet reads a set on a friend: its snapshots' count and the newest
// snapshot (label from its bwf-label tag, time, paths).
func (d *Daemon) remoteSet(ctx context.Context, rr *restic.Restic, st *state.State, p *state.Pairing, id string) (localapi.RemoteSet, []string, error) {
	rs := localapi.RemoteSet{ID: id}
	repo, err := d.friendRepo(st, p, id)
	if err != nil {
		return rs, nil, err
	}
	c, cancel := context.WithTimeout(ctx, resticTimeout)
	defer cancel()
	snaps, err := rr.Snapshots(c, repo)
	if err != nil {
		if restic.IsBadPassword(err) {
			return rs, nil, errors.New("cannot be opened with this household key")
		}
		return rs, nil, err
	}
	rs.Snapshots = len(snaps)
	sort.SliceStable(snaps, func(i, j int) bool { return snaps[i].Time.Before(snaps[j].Time) })
	if len(snaps) == 0 {
		return rs, nil, nil
	}
	newest := snaps[len(snaps)-1]
	rs.Label, rs.NewestSnapshotAt = labelFromTags(newest.Tags), newest.Time.UTC()
	return rs, newest.Paths, nil
}

// handleRemoteSets is GET /v1/recovery/remote-sets.
func (d *Daemon) handleRemoteSets(_ http.ResponseWriter, r *http.Request) (any, error) {
	st := d.store.Get()
	if st.Recovery.HouseholdKey.IsZero() {
		return nil, conflict("this box has no household key: import it first with bwf recovery import")
	}
	rr, err := d.resticFor(r.Context())
	if err != nil {
		return nil, conflict("restic is not available: " + err.Error())
	}
	reported := d.reportedSets()
	out := localapi.RemoteSets{Partners: []localapi.RemotePartnerSets{}}
	for i := range st.Pairings {
		p := &st.Pairings[i]
		ps := localapi.RemotePartnerSets{PartnerID: p.ID, Partner: partnerName(*p), Sets: []localapi.RemoteSet{}}
		ids, ok := reported[p.ID]
		if !ok {
			ps.Error = "no status report from " + ps.Partner + " yet (is it connected?)"
		}
		for _, id := range ids {
			if _, mine := st.BackupSet(id); mine {
				continue
			}
			rs, _, err := d.remoteSet(r.Context(), rr, st, p, id)
			if err != nil {
				rs.Error = err.Error()
			}
			ps.Sets = append(ps.Sets, rs)
		}
		out.Partners = append(out.Partners, ps)
	}
	return out, nil
}

// handleAdopt is POST /v1/recovery/adopt: a set definition rebuilt from
// a friend's copy (label and sources from its newest snapshot), paused,
// going to that friend.
func (d *Daemon) handleAdopt(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.AdoptRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	if !household.ValidSetID(req.SetID) {
		return nil, badRequest("set_id: must be 32 lowercase hex characters")
	}
	st := d.store.Get()
	if st.Recovery.HouseholdKey.IsZero() {
		return nil, conflict("this box has no household key: import it first with bwf recovery import")
	}
	if _, ok := st.BackupSet(req.SetID); ok {
		return nil, conflict("this box already has a backup set with that id")
	}
	p, err := findPartner(st, req.Partner)
	if err != nil {
		return nil, err
	}
	rr, err := d.resticFor(r.Context())
	if err != nil {
		return nil, conflict("restic is not available: " + err.Error())
	}
	rs, paths, err := d.remoteSet(r.Context(), rr, st, p, req.SetID)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return nil, err
		}
		return nil, conflict(fmt.Sprintf("cannot read the set on %s: %v", partnerName(*p), err))
	}
	if rs.Snapshots == 0 {
		return nil, conflict(fmt.Sprintf("the set on %s has no snapshot to adopt", partnerName(*p)))
	}
	label := rs.Label
	if label == "" {
		label = "Recovered " + shortID(req.SetID)
	}
	sources := slices.Clone(paths)
	if len(sources) == 0 {
		return nil, conflict("the newest snapshot names no paths")
	}
	now := d.now().UTC()
	reported := d.reportedSets()
	var adopted localapi.Set
	pid := p.ID
	err = d.store.Update(func(s *state.State) error {
		if _, ok := s.BackupSet(req.SetID); ok {
			return conflict("this box already has a backup set with that id")
		}
		if len(s.Sets) >= state.MaxSets {
			return conflict(fmt.Sprintf("this box already has %d backup sets, the most it allows", state.MaxSets))
		}
		lbl := label
		for n := 2; slices.ContainsFunc(s.Sets, func(o state.BackupSet) bool { return strings.EqualFold(o.Label, lbl) }); n++ {
			lbl = fmt.Sprintf("%s (%d)", label, n)
		}
		b := state.BackupSet{
			ID: req.SetID, Label: lbl, Sources: sources, Excludes: []string{},
			Destinations: []state.SetDestination{{PairingID: pid, AddedAt: now}},
			Schedule:     state.Schedule{Interval: defaultSetInterval, At: "02:00", Jitter: defaultSetJitter},
			Retention:    state.DefaultRetention(),
			CreatedAt:    now,
			Paused:       true,
		}
		if err := checkPerFriendCap(s, nil, &b, reported); err != nil {
			return err
		}
		s.Sets = append(s.Sets, b)
		adopted = d.setView(s, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.log.Info("backup set adopted from a friend's copy", "set_id", adopted.ID, "label", adopted.Label, "partner", partnerName(*p))
	d.event(evSets, "", "", "Backup set %q adopted from the copy on %s; it is paused until you resume it.", adopted.Label, partnerName(*p))
	d.wakeRunner()
	return adopted, nil
}
