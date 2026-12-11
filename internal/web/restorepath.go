package web

import (
	"runtime"
	"strings"
)

// restoredUnder is where restic puts src when it restores into target
// (contracts §19.10): under target by its full original path. A Windows
// path (C:\Users\me, or restic's /C/Users/me) goes under target\C\Users\me;
// any other path is appended to target.
func restoredUnder(target, src string) string {
	winTarget := len(target) >= 2 && target[1] == ':'
	switch {
	case len(src) >= 3 && src[1] == ':' && (src[2] == '\\' || src[2] == '/'):
		return strings.TrimRight(target, `\/`) + `\` + src[:1] + strings.ReplaceAll(src[2:], "/", `\`)
	case winTarget && strings.HasPrefix(src, "/"):
		return strings.TrimRight(target, `\/`) + strings.ReplaceAll(src, "/", `\`)
	}
	return strings.TrimRight(target, "/") + src
}

// restoreExample is the device restore page's example of where a file
// goes, for this computer's system.
type restoreExample struct{ Into, File, At string }

func restoreExampleFor(goos string) restoreExample {
	if goos == "windows" {
		e := restoreExample{Into: `C:\restore`, File: `C:\Users\me\notes.txt`}
		e.At = restoredUnder(e.Into, e.File)
		return e
	}
	e := restoreExample{Into: "/restore", File: "/home/me/notes.txt"}
	e.At = restoredUnder(e.Into, e.File)
	return e
}

// thisRestoreExample is restoreExampleFor this computer.
func thisRestoreExample() restoreExample { return restoreExampleFor(runtime.GOOS) }
