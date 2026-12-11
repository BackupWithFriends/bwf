package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic"
	"github.com/backupwithfriends/bwf/internal/restoreplan"
)

// A restore is laid out by backed-up folder (contracts §19.12.1,
// restoreplan): each folder goes to its own destination, restic restores
// the folder's parent with an include of the folder into a staging folder
// beside the destination, and the folder is then renamed into place. A
// rename keeps the folder's own restored permissions and times, and no
// folder above it is created (measured on Windows with restic 0.18.1: a
// restored C\Users took C:\Users's permissions, so a normal user could not
// delete the restore).

// pickSnapshot finds ref ("latest" or a snapshot id or its start) among
// snaps.
func pickSnapshot(snaps []restic.Snapshot, ref string) (restic.Snapshot, error) {
	if len(snaps) == 0 {
		return restic.Snapshot{}, conflict("there is no snapshot to restore yet")
	}
	if ref == "latest" {
		return slices.MaxFunc(snaps, func(a, b restic.Snapshot) int { return a.Time.Compare(b.Time) }), nil
	}
	var hit []restic.Snapshot
	for _, s := range snaps {
		if strings.HasPrefix(s.ID, ref) {
			hit = append(hit, s)
		}
	}
	switch len(hit) {
	case 0:
		return restic.Snapshot{}, notFound("no snapshot " + ref)
	case 1:
		return hit[0], nil
	}
	return restic.Snapshot{}, badRequest("snapshot: " + ref + " matches more than one snapshot; give more of its id")
}

// planRestore lays a restore of snap out and checks every destination
// (checkTarget: absolute, outside the data directory, new or empty,
// mounted in a container unless forced; none inside another).
func (d *Daemon) planRestore(snap restic.Snapshot, target string, includes []string, dests map[string]string, force bool) ([]restoreplan.Folder, error) {
	if target != "" {
		if !filepath.IsAbs(target) {
			return nil, badRequest("target: must be an absolute path")
		}
		target = filepath.Clean(target)
	}
	windows := runtime.GOOS == "windows"
	fs, err := restoreplan.Plan(restoreplan.Request{
		Paths: snap.Paths, Includes: includes, Target: target, Destinations: dests,
		Join:   filepath.Join,
		Escape: func(p string) string { return includePattern(p, windows) },
	})
	if err != nil {
		return nil, badRequest(err.Error())
	}
	fold := windows || runtime.GOOS == "darwin"
	key := func(p string) string {
		if fold {
			return strings.ToLower(p)
		}
		return p
	}
	for i := range fs {
		if fs[i].To == "" {
			continue // left out
		}
		to, err := d.checkTarget(fs[i].To, force)
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) {
				ae.msg = strings.Replace(ae.msg, "target: ", "destination of "+fs[i].From+": ", 1)
			}
			return nil, err
		}
		fs[i].To = to
		for _, g := range fs[:i] {
			if g.To == "" {
				continue
			}
			a, b := key(to), key(g.To)
			if a == b || strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator)) {
				return nil, badRequest(fmt.Sprintf("destinations: %s (for %s) and %s (for %s) overlap; give each folder its own place", g.To, g.From, to, fs[i].From))
			}
		}
	}
	return fs, nil
}

// jobFolders is a plan as the API shows it: a job's folders, or with
// all, a plan's (left-out folders too, and the default destinations).
func jobFolders(fs []restoreplan.Folder, all bool) []localapi.RestoreFolder {
	var out []localapi.RestoreFolder
	for _, f := range fs {
		if all {
			out = append(out, localapi.RestoreFolder{From: f.From, To: f.To, Default: f.Default})
		} else if f.To != "" {
			out = append(out, localapi.RestoreFolder{From: f.From, To: f.To})
		}
	}
	return out
}

// restoreRun runs one restic restore (snapshot may be "id:/sub/path").
type restoreRun func(ctx context.Context, snapshot, target string, includes []string) ([]string, error)

// runPlan restores each folder of a plan from snapshot id, in order. A
// folder that fails does not stop the others (restic itself restores
// what it can of a folder and reports the rest); a cancel does. What was
// restored stays. Warnings and errors name their folder when there is
// more than one.
func runPlan(ctx context.Context, run restoreRun, jobID, id string, fs []restoreplan.Folder) ([]string, error) {
	var warnings, failed []string
	for i, f := range fs {
		if err := ctx.Err(); err != nil {
			return warnings, err
		}
		w, err := restoreFolder(ctx, run, jobID, id, f, i)
		for _, x := range w {
			if len(fs) > 1 {
				x = f.From + ": " + x
			}
			warnings = append(warnings, x)
		}
		if err != nil {
			if ctx.Err() != nil {
				return warnings, err
			}
			msg := err.Error()
			if len(fs) > 1 {
				msg = f.From + ": " + msg
			}
			failed = append(failed, msg)
		}
	}
	if len(failed) > 0 {
		return warnings, errors.New(strings.Join(failed, "; "))
	}
	return warnings, nil
}

// restoreFolder restores one folder into f.To. When f.To keeps the
// folder's own name (the usual case), restic restores straight into its
// parent (it leaves the parent's own metadata alone; measured). Otherwise
// it restores into a staging folder beside f.To and the folder is renamed
// into place; after a failure or a cancel what was restored is still
// moved into f.To.
func restoreFolder(ctx context.Context, run restoreRun, jobID, id string, f restoreplan.Folder, i int) ([]string, error) {
	if f.Parent == "" { // the snapshot's root itself (a backup of /)
		return run(ctx, id, f.To, f.Includes)
	}
	src := id
	if f.Parent != "/" {
		src = id + ":" + f.Parent
	}
	// An empty destination that exists makes way for the restored folder.
	if fi, err := os.Lstat(f.To); err == nil && fi.IsDir() {
		if err := os.Remove(f.To); err != nil {
			return nil, fmt.Errorf("destination %s: %w", f.To, err)
		}
	}
	dir := filepath.Dir(f.To)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("destination %s: %w", f.To, err)
	}
	if filepath.Base(f.To) == f.Base {
		w, err := run(ctx, src, dir, f.Includes)
		if _, serr := os.Lstat(f.To); serr != nil && err == nil {
			err = errors.New("nothing in the snapshot matched what was asked for")
		}
		return w, err
	}
	stage := filepath.Join(dir, fmt.Sprintf(".bwf-restore-%s-%d", jobID, i))
	w, err := run(ctx, src, stage, f.Includes)
	got := filepath.Join(stage, f.Base)
	// restic names the staging folder; the person knows the destination.
	for j := range w {
		w[j] = strings.ReplaceAll(w[j], got, f.To)
	}
	if err != nil && strings.Contains(err.Error(), got) {
		err = errors.New(strings.ReplaceAll(err.Error(), got, f.To))
	}
	if fi, serr := os.Lstat(got); serr == nil {
		if rerr := moveRestored(got, f.To, fi); rerr != nil {
			return w, fmt.Errorf("moving the restored folder into %s: %v (it is in %s)", f.To, rerr, got)
		}
	} else if err == nil {
		err = errors.New("nothing in the snapshot matched what was asked for")
	}
	os.Remove(stage) // empty now; left when the move failed
	return w, err
}

// moveRestored renames a restored folder into place. Moving a directory
// to another parent needs write permission on it (to update its ".."), so
// a folder restored read-only gets the owner's write bit for the move and
// its mode back after it.
func moveRestored(from, to string, fi os.FileInfo) error {
	err := os.Rename(from, to)
	if err == nil || !errors.Is(err, os.ErrPermission) || !fi.IsDir() || fi.Mode().Perm()&0o200 != 0 {
		return err
	}
	if cerr := os.Chmod(from, fi.Mode().Perm()|0o200); cerr != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		os.Chmod(from, fi.Mode().Perm())
		return err
	}
	return os.Chmod(to, fi.Mode().Perm())
}

// restoreTotals adds up the files and bytes restored into each folder.
func restoreTotals(fs []restoreplan.Folder) (files, bytes int64) {
	for _, f := range fs {
		n, b := treeSize(f.To)
		files, bytes = files+n, bytes+b
	}
	return files, bytes
}

// restorePlaces lists a plan's destinations for logs and events.
func restorePlaces(fs []restoreplan.Folder) string {
	s := make([]string, len(fs))
	for i, f := range fs {
		s[i] = f.To
	}
	return strings.Join(s, ", ")
}
