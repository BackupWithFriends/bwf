package folders

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Presets of what to back up (contracts §32.2): each fills the folders of
// its kind that exist on this computer and the patterns it leaves out.
// Nothing here writes anything.

// Preset is one resolved preset.
type Preset struct {
	ID       string
	Name     string
	Sources  []string // existing folders; never nil
	Excludes []string // restic --exclude patterns; never nil
	Note     string
}

// PresetEnv is the outside world of Presets.
type PresetEnv struct {
	Env
	Glob func(string) ([]string, error) // filepath.Glob
	// Places are a server's likely data folders (browse.Places), searched
	// for photo and document folders.
	Places []string
	// DataDir is bwf's data folder: no preset folder is it or inside it.
	DataDir string
}

// RealPresetEnv is this process's world; system: a system install's
// (every account's folders, contracts §35.7).
func RealPresetEnv(places []string, dataDir string, system bool) PresetEnv {
	env := RealEnv()
	if system {
		env = SystemEnv()
	}
	return PresetEnv{Env: env, Glob: filepath.Glob, Places: places, DataDir: dataDir}
}

// MaxPresetSources bounds a preset's folders (a set takes 32).
const MaxPresetSources = 16

// Names of folders that hold photos or documents, compared in lower case.
var (
	photoNames    = []string{"photo", "photos", "pictures"}
	documentNames = []string{"documents", "document", "docs"}
)

// Exclusion lists (contracts §32.2). Patterns without a leading slash
// match at any depth, as restic --exclude does ("node_modules" leaves out
// every folder of that name; ".config/**/Cache" every Cache folder under
// a .config).
var (
	// PhotoExcludes: thumbnails that NAS systems and file managers make.
	PhotoExcludes = []string{"@eaDir", ".@__thumb", ".thumbnails", "Thumbs.db", ".DS_Store"}
	// DocumentExcludes: the lock files of open office documents.
	DocumentExcludes = []string{"~$*", ".~lock.*#", "@eaDir", "Thumbs.db", ".DS_Store"}
	// HomeExcludes: caches, the trash, browser caches, build folders.
	HomeExcludes = []string{
		".cache", ".local/share/Trash", ".Trash", ".Trash-*", "node_modules",
		".config/**/Cache", ".config/**/Code Cache", ".config/**/GPUCache", ".mozilla/**/cache2",
		".var/app/*/cache", "Library/Caches", ".npm/_cacache", "@eaDir",
	}
)

// homeExcludesWindows are the Windows browser caches and temporary files,
// as absolute paths, added to HomeExcludes on Windows.
func homeExcludesWindows(env Env) []string {
	out := CachePatterns("windows", env)
	if l := getenv(env, "LOCALAPPDATA"); l != "" {
		out = append(out,
			join("windows", l, "Google", "Chrome", "User Data", "*", "Cache"),
			join("windows", l, "Microsoft", "Edge", "User Data", "*", "Cache"),
			join("windows", l, "Mozilla", "Firefox", "Profiles", "*", "cache2"))
	}
	return out
}

// DockerNote is shown with the Docker volumes preset.
const DockerNote = "Stop a container that runs a database, or use its own export, for a copy that restores cleanly."

// Presets resolves the presets of what to back up, in the order of
// localapi.PresetNames: on a client from the account's own folders, on a
// server from its data places and /home.
func Presets(goos string, device bool, env PresetEnv) []Preset {
	stat := env.Stat
	if stat == nil {
		stat = os.Stat
	}
	glob := env.Glob
	if glob == nil {
		glob = filepath.Glob
	}
	isDir := func(p string) bool {
		fi, err := stat(p)
		return err == nil && fi.IsDir()
	}
	globDirs := func(pat string) []string {
		m, _ := glob(pat)
		sort.Strings(m)
		return slices.DeleteFunc(m, func(p string) bool { return !isDir(p) })
	}
	var photos, docs, home, docker []string
	homeX := slices.Clone(HomeExcludes)
	if device && env.Profiles != nil && (goos == "windows" || goos == "darwin") {
		// A system install's client: every account's folders (§35.7).
		for _, p := range env.Profiles {
			photos = append(photos, join(goos, p, "Pictures"))
			docs = append(docs, join(goos, p, "Documents"), join(goos, p, "Desktop"))
			home = append(home, p)
		}
		if goos == "windows" {
			for _, pe := range profileEnvs(goos, env.Env) {
				homeX = append(homeX, homeExcludesWindows(pe)...)
			}
		}
	} else if device {
		known := func(id string) string {
			if env.Known != nil {
				if p, err := env.Known(id); err == nil && p != "" {
					return p
				}
			}
			if env.Home == "" {
				return ""
			}
			return join(goos, env.Home, id)
		}
		photos = []string{known("Pictures")}
		docs = []string{known("Documents"), known("Desktop")}
		home = []string{env.Home}
		switch goos {
		case "windows":
			homeX = append(homeX, homeExcludesWindows(env.Env)...)
		case "darwin":
		default:
			homeX = append(homeX, CachePatterns(goos, env.Env)...)
			if env.Home != "" {
				docker = append(docker, join(goos, env.Home, ".local", "share", "containers", "storage", "volumes"))
			}
			docker = append(docker, "/var/lib/docker/volumes")
		}
	} else {
		for _, pl := range env.Places {
			for _, pat := range []string{"", "*", "*/*", "homes/*/*"} {
				for _, p := range globDirs(join(goos, pl, pat)) {
					if goos == "windows" && windowsTemplate(p) {
						continue
					}
					switch n := strings.ToLower(base(goos, p)); {
					case slices.Contains(photoNames, n):
						photos = append(photos, p)
					case slices.Contains(documentNames, n):
						docs = append(docs, p)
					}
				}
			}
		}
		for _, n := range []string{"Pictures", "Photos"} {
			photos = append(photos, globDirs("/home/*/"+n)...)
		}
		docs = append(docs, globDirs("/home/*/Documents")...)
		home = append([]string{"/home"}, globDirs("/volume[0-9]*/homes")...)
		docker = []string{"/var/lib/docker/volumes", "/var/lib/containers/storage/volumes", "/mnt/user/appdata"}
		docker = append(docker, globDirs("/volume[0-9]*/@docker/volumes")...)
		docker = append(docker, globDirs("/volume[0-9]*/docker")...)
		docker = append(docker, globDirs("/home/*/.local/share/containers/storage/volumes")...)
	}
	keep := func(cands []string) []string { return keepFolders(goos, cands, isDir, env.DataDir) }
	out := []Preset{
		{ID: "photos", Name: "Photos", Sources: keep(photos), Excludes: slices.Clone(PhotoExcludes)},
		{ID: "documents", Name: "Documents", Sources: keep(docs), Excludes: slices.Clone(DocumentExcludes)},
		{ID: "home", Name: "Home folder", Sources: keep(home), Excludes: homeX},
	}
	// Docker Desktop keeps its volumes inside its own virtual machine on
	// Windows and macOS, out of a client's reach: no such preset there.
	if !device || (goos != "windows" && goos != "darwin") {
		out = append(out, Preset{ID: "docker", Name: "Docker volumes", Sources: keep(docker), Excludes: []string{}, Note: DockerNote})
	}
	return out
}

// keepFolders keeps the candidates that exist as folders, are not bwf's
// data folder or inside it, and are not inside another kept candidate;
// at most MaxPresetSources, in order.
func keepFolders(goos string, cands []string, isDir func(string) bool, dataDir string) []string {
	var ok []string
	dd := ""
	if dataDir != "" {
		dd = key(goos, dataDir)
	}
	for _, p := range cands {
		if p == "" || !isDir(p) {
			continue
		}
		kp := key(goos, p)
		if dd != "" && (kp == dd || strings.HasPrefix(kp, dd+"/")) {
			continue
		}
		if real, err := filepath.EvalSymlinks(p); err == nil && dd != "" {
			kr := key(goos, real)
			if kr == dd || strings.HasPrefix(kr, dd+"/") {
				continue
			}
		}
		ok = append(ok, p)
	}
	out := []string{}
	for i, p := range ok {
		kp, drop := key(goos, p), false
		for j, q := range ok {
			kq := key(goos, q)
			if (kp == kq && j < i) || (kp != kq && strings.HasPrefix(kp, kq+"/")) {
				drop = true
				break
			}
		}
		if !drop && len(out) < MaxPresetSources {
			out = append(out, p)
		}
	}
	return out
}

// windowsTemplate: p is in a folder of Windows itself, not a person's: a
// profile template (Default, Default User), the All Users link, or
// ProgramData, Windows and Program Files (measured on Windows 11: a
// server's documents preset listed C:\Users\Default\Documents and
// C:\ProgramData\Documents).
func windowsTemplate(p string) bool {
	for _, e := range strings.Split(strings.ToLower(strings.ReplaceAll(p, "/", `\`)), `\`) {
		switch e {
		case "default", "default user", "all users", "programdata", "windows", "program files", "program files (x86)":
			return true
		}
	}
	return false
}
