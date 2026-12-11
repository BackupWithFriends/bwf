// Package folders suggests what a device's user would usually back up
// (contracts §28.3). Nothing here writes anything: a suggestion is stored
// only when the user saves it.
package folders

import (
	"io/fs"
	"os"
	"path"
	"runtime"
	"strings"
)

// Suggestion is what this computer's user would usually back up.
type Suggestion struct {
	Sources  []string `json:"sources"`  // existing directories, absolute; never nil
	Excludes []string `json:"excludes"` // patterns as restic takes them; never nil
}

// Env is the outside world of a suggestion, replaced in tests.
type Env struct {
	Home   string                            // os.UserHomeDir
	Getenv func(string) string               // os.Getenv
	Known  func(id string) (string, error)   // Windows known folders: "Documents", "Desktop", "Pictures"
	Stat   func(string) (fs.FileInfo, error) // os.Stat (follows links)
	// Profiles are the home folders of the computer's accounts, for a
	// system install's client (contracts §35.7), whose bwfd runs as
	// LocalSystem or root: the suggestions are then each account's
	// folders, not the service account's. nil otherwise.
	Profiles []string
}

// SystemEnv is a system install's environment: RealEnv with the
// computer's accounts (Profiles).
func SystemEnv() Env {
	e := RealEnv()
	e.Profiles = Profiles(runtime.GOOS, os.Getenv, os.ReadDir, os.Stat)
	if e.Profiles == nil {
		e.Profiles = []string{}
	}
	return e
}

// SuggestSystem is Suggest for a system install (contracts §35.7).
func SuggestSystem() Suggestion { return suggest(runtime.GOOS, SystemEnv()) }

// Profiles lists the home folders of the accounts that have one: on
// Windows the folders of %SystemDrive%\Users with an NTUSER.DAT (not
// Public or Default), on macOS those of /Users with a Library folder (not
// Shared or Guest), sorted. nil on other systems.
func Profiles(goos string, getenv func(string) string, readDir func(string) ([]fs.DirEntry, error),
	stat func(string) (fs.FileInfo, error)) []string {
	var root, marker string
	skip := map[string]bool{}
	switch goos {
	case "windows":
		root, marker = `C:\Users`, "NTUSER.DAT"
		if d := getenv("SystemDrive"); d != "" {
			root = d + `\Users`
		}
		for _, n := range []string{"public", "default", "default user", "all users"} {
			skip[n] = true
		}
	case "darwin":
		root, marker = "/Users", "Library"
		skip["shared"], skip["guest"] = true, true
	default:
		return nil
	}
	ents, err := readDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || strings.HasPrefix(n, ".") || skip[strings.ToLower(n)] {
			continue
		}
		p := join(goos, root, n)
		if _, err := stat(join(goos, p, marker)); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// profileEnvs are env as seen by each account of env.Profiles: its home
// and, on Windows, its local application data.
func profileEnvs(goos string, env Env) []Env {
	var out []Env
	for _, p := range env.Profiles {
		p := p
		out = append(out, Env{Home: p, Stat: env.Stat, Getenv: func(k string) string {
			switch k {
			case "USERPROFILE":
				return p
			case "LOCALAPPDATA":
				if goos == "windows" {
					return join(goos, p, "AppData", "Local")
				}
			}
			return ""
		}})
	}
	return out
}

// RealEnv is this process's environment.
func RealEnv() Env {
	home, _ := os.UserHomeDir()
	return Env{Home: home, Getenv: os.Getenv, Known: knownFolder, Stat: os.Stat}
}

// Suggest computes the suggestion for the account bwfd runs as.
func Suggest() Suggestion { return suggest(runtime.GOOS, RealEnv()) }

// CachePatterns are the cache and trash folders that "Skip caches and the
// trash" adds to the excludes, as absolute paths.
func CachePatterns(goos string, env Env) []string {
	if env.Profiles != nil {
		out := []string{}
		for _, pe := range profileEnvs(goos, env) {
			out = append(out, CachePatterns(goos, pe)...)
		}
		return out
	}
	out := BaseCachePatterns(goos, env)
	if goos != "windows" && goos != "darwin" && env.Home != "" {
		// Flatpak and Snap keep their caches inside the home folder.
		out = append(out, join(goos, env.Home, ".var", "app", "*", "cache"), join(goos, env.Home, "snap", "*", "*", ".cache"))
	}
	return out
}

// BaseCachePatterns are the patterns of the earlier version: a device
// saved before §28.3 holds only these.
func BaseCachePatterns(goos string, env Env) []string {
	out := []string{}
	switch goos {
	case "windows":
		if l := getenv(env, "LOCALAPPDATA"); l != "" {
			out = append(out, join(goos, l, "Temp"), join(goos, l, "Microsoft", "Windows", "INetCache"))
		}
	case "darwin":
		if env.Home != "" {
			out = append(out, join(goos, env.Home, "Library", "Caches"), join(goos, env.Home, ".Trash"))
		}
	default:
		if env.Home != "" {
			out = append(out, join(goos, env.Home, ".cache"), join(goos, env.Home, ".local", "share", "Trash"))
		}
	}
	return out
}

func suggest(goos string, env Env) Suggestion {
	var cands []string
	switch {
	case env.Profiles != nil && (goos == "windows" || goos == "darwin"):
		for _, p := range env.Profiles {
			for _, n := range []string{"Documents", "Desktop", "Pictures"} {
				cands = append(cands, join(goos, p, n))
			}
		}
	case goos == "windows":
		for _, id := range []string{"Documents", "Desktop", "Pictures"} {
			p := ""
			if env.Known != nil {
				if k, err := env.Known(id); err == nil {
					p = k
				}
			}
			if p == "" {
				profile := getenv(env, "USERPROFILE")
				if profile == "" {
					profile = env.Home
				}
				if profile != "" {
					p = join(goos, profile, id)
				}
			}
			if p != "" {
				cands = append(cands, p)
			}
		}
	case goos == "darwin":
		if env.Home != "" {
			for _, n := range []string{"Documents", "Desktop", "Pictures"} {
				cands = append(cands, join(goos, env.Home, n))
			}
		}
	default:
		if env.Home != "" {
			cands = append(cands, env.Home)
		}
	}
	out := Suggestion{Sources: []string{}, Excludes: []string{}}
	stat := env.Stat
	if stat == nil {
		stat = os.Stat
	}
	var existing []string
	for _, p := range cands {
		if goos != "windows" && !path.IsAbs(p) {
			continue
		}
		if fi, err := stat(p); err == nil && fi.IsDir() {
			existing = append(existing, p)
		}
	}
	for i, p := range existing {
		dropped := false
		for j, q := range existing {
			if i == j {
				continue
			}
			kp, kq := key(goos, p), key(goos, q)
			// A duplicate keeps its first; a path inside another goes.
			if (kp == kq && j < i) || strings.HasPrefix(kp, kq+"/") {
				dropped = true
				break
			}
		}
		if !dropped {
			out.Sources = append(out.Sources, p)
		}
	}
	if len(out.Sources) > 0 {
		out.Excludes = CachePatterns(goos, env)
	}
	return out
}

func getenv(env Env, k string) string {
	if env.Getenv == nil {
		return ""
	}
	return env.Getenv(k)
}

// join joins with the separator of goos, so that a path of any system
// can be built and tested on any other (path/filepath follows the system
// the program runs on).
func join(goos string, elem ...string) string {
	if goos != "windows" {
		return path.Join(elem...)
	}
	var parts []string
	for _, e := range elem {
		if e != "" {
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, `\`)
}

// base is the last element of p as goos reads it.
func base(goos, p string) string {
	if goos != "windows" {
		return path.Base(p)
	}
	return p[strings.LastIndexAny(p, `\/`)+1:]
}

// key is a path as compared: slashes, no trailing slash, and lower case on
// Windows.
func key(goos, p string) string {
	if goos == "windows" {
		p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	}
	return strings.TrimRight(p, "/")
}
