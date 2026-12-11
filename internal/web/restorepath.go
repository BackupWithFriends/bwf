package web

import (
	"net/http"
	"path"
	"runtime"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restoreplan"
)

// restoredAs is where a restore into target puts the backed-up folder
// src by default (contracts §19.12.1): under target by its own name (a
// drive by its letter), never by its full original path.
func restoredAs(target, src string) string {
	name := strings.TrimRight(strings.ReplaceAll(src, `\`, "/"), "/")
	if len(name) == 2 && name[1] == ':' {
		name = name[:1]
	}
	name = path.Base(name)
	if len(target) >= 2 && target[1] == ':' {
		return strings.TrimRight(target, `\/`) + `\` + name
	}
	return strings.TrimRight(target, "/") + "/" + name
}

// restoreExample is the restore pages' example of where a backed-up
// folder goes, for this computer's system.
type restoreExample struct{ Into, Folder, At string }

func restoreExampleFor(goos string) restoreExample {
	e := restoreExample{Into: "/restore", Folder: "/home/me/Documents"}
	if goos == "windows" {
		e = restoreExample{Into: `C:\restore`, Folder: `C:\Users\me\Documents`}
	}
	e.At = restoredAs(e.Into, e.Folder)
	return e
}

// thisRestoreExample is restoreExampleFor this computer.
func thisRestoreExample() restoreExample { return restoreExampleFor(runtime.GOOS) }

// restoreFolderRow is one backed-up folder on a restore form: where it
// goes, and where it would go by default (to tell a destination the
// person typed from one that follows the target).
type restoreFolderRow struct{ From, To, Default string }

// formFolders reads the folder rows a restore form sent back: a
// destination that differs from its default is the folder's own ("" leaves
// it out); one equal to its default follows the target, which may have
// changed.
func formFolders(r *http.Request) (rows []restoreFolderRow, dests map[string]string) {
	from, def, to := r.PostForm["folder"], r.PostForm["default"], r.PostForm["dest"]
	for i := range from {
		if i >= len(def) || i >= len(to) {
			break
		}
		row := restoreFolderRow{From: from[i], Default: def[i], To: strings.TrimSpace(to[i])}
		rows = append(rows, row)
		if row.To != row.Default {
			if dests == nil {
				dests = map[string]string{}
			}
			dests[row.From] = row.To
		}
	}
	return rows, dests
}

// planRows are a plan's folders as form rows.
func planRows(fs []localapi.RestoreFolder) []restoreFolderRow {
	rows := make([]restoreFolderRow, len(fs))
	for i, f := range fs {
		rows[i] = restoreFolderRow{From: f.From, To: f.To, Default: f.Default}
	}
	return rows
}

// restoreClashes are the notes a folder list gets when a restore would
// rename one of its folders (two folders with the same last name). v is
// the folders, as a list or one per line.
func restoreClashes(v any) []string {
	var paths []string
	switch x := v.(type) {
	case []string:
		paths = x
	case string:
		paths = splitLines(x)
	}
	var out []string
	for _, c := range restoreplan.Clashes(paths) {
		out = append(out, c.First+" and "+c.Second+" have the same name: a restore calls the second one \""+c.Name+"\".")
	}
	return out
}
