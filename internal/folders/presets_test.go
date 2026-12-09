package folders

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func globOf(dirs []string) func(string) ([]string, error) {
	return func(pat string) ([]string, error) {
		var out []string
		for _, d := range dirs {
			if ok, _ := filepath.Match(pat, d); ok {
				out = append(out, d)
			}
		}
		return out, nil
	}
}

func presetByID(ps []Preset, id string) Preset {
	for _, p := range ps {
		if p.ID == id {
			return p
		}
	}
	return Preset{}
}

// TestPresetsServer: a Synology box with photo and document shares, a
// home share and Docker's volumes; the data folder is never a preset
// folder; a folder inside another is dropped.
func TestPresetsServer(t *testing.T) {
	dirs := []string{
		"/volume1", "/volume1/photo", "/volume1/photo/Photos", "/volume1/homes", "/volume1/homes/alex",
		"/volume1/homes/alex/Photos", "/volume1/shared", "/volume1/shared/Documents", "/volume1/docker",
		"/volume1/docker/bwf", "/volume1/docker/bwf/photos", "/home", "/home/sam", "/home/sam/Pictures",
	}
	env := PresetEnv{Env: Env{Stat: statOf(dirs)}, Glob: globOf(dirs), Places: []string{"/volume1", "/home"},
		DataDir: "/volume1/docker/bwf"}
	ps := Presets("linux", false, env)
	var ids []string
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	if !reflect.DeepEqual(ids, []string{"photos", "documents", "home", "docker"}) {
		t.Fatalf("ids %v", ids)
	}
	if got := presetByID(ps, "photos").Sources; !reflect.DeepEqual(got, []string{"/volume1/photo", "/volume1/homes/alex/Photos", "/home/sam/Pictures"}) {
		t.Errorf("photos %v", got)
	}
	if got := presetByID(ps, "documents").Sources; !reflect.DeepEqual(got, []string{"/volume1/shared/Documents"}) {
		t.Errorf("documents %v", got)
	}
	if got := presetByID(ps, "home").Sources; !reflect.DeepEqual(got, []string{"/home", "/volume1/homes"}) {
		t.Errorf("home %v", got)
	}
	if got := presetByID(ps, "docker"); !reflect.DeepEqual(got.Sources, []string{"/volume1/docker"}) || got.Note == "" {
		t.Errorf("docker %+v (the data folder inside it is left out by the backup)", got)
	}
	if got := presetByID(ps, "home").Excludes; !slices.Contains(got, "node_modules") || !slices.Contains(got, ".cache") {
		t.Errorf("home excludes %v", got)
	}
}

// TestPresetsDataDir: a preset folder that is the data folder or inside
// it is never offered.
func TestPresetsDataDir(t *testing.T) {
	dirs := []string{"/srv", "/srv/bwf", "/srv/bwf/photos"}
	env := PresetEnv{Env: Env{Stat: statOf(dirs)}, Glob: globOf(dirs), Places: []string{"/srv/bwf"}, DataDir: "/srv/bwf"}
	if got := presetByID(Presets("linux", false, env), "photos").Sources; len(got) != 0 {
		t.Errorf("photos %v, want none", got)
	}
}

// TestPresetsClient: the account's own folders, and the cache patterns
// of "Skip caches" with the home folder.
func TestPresetsClient(t *testing.T) {
	dirs := []string{"/home/alex", "/home/alex/Pictures", "/home/alex/Documents"}
	env := PresetEnv{Env: Env{Home: "/home/alex", Stat: statOf(dirs)}, Glob: globOf(dirs)}
	ps := Presets("linux", true, env)
	if got := presetByID(ps, "photos").Sources; !reflect.DeepEqual(got, []string{"/home/alex/Pictures"}) {
		t.Errorf("photos %v", got)
	}
	if got := presetByID(ps, "documents").Sources; !reflect.DeepEqual(got, []string{"/home/alex/Documents"}) {
		t.Errorf("documents %v (no Desktop here)", got)
	}
	home := presetByID(ps, "home")
	if !reflect.DeepEqual(home.Sources, []string{"/home/alex"}) {
		t.Errorf("home %v", home.Sources)
	}
	for _, p := range CachePatterns("linux", env.Env) {
		if !slices.Contains(home.Excludes, p) {
			t.Errorf("home excludes lack %s", p)
		}
	}
	if got := presetByID(ps, "docker").Sources; len(got) != 0 {
		t.Errorf("docker %v, want none", got)
	}
	// Windows: the known folders, and the browser caches as absolute paths.
	const wh = `C:\Users\u`
	wenv := PresetEnv{Env: envOf(wh, map[string]string{"LOCALAPPDATA": wh + `\AppData\Local`},
		map[string]string{"Pictures": wh + `\OneDrive\Pictures`}, wh, wh+`\OneDrive\Pictures`)}
	wps := Presets("windows", true, wenv)
	if got := presetByID(wps, "photos").Sources; !reflect.DeepEqual(got, []string{wh + `\OneDrive\Pictures`}) {
		t.Errorf("windows photos %v", got)
	}
	if got := presetByID(wps, "home").Excludes; !slices.Contains(got, wh+`\AppData\Local\Google\Chrome\User Data\*\Cache`) {
		t.Errorf("windows home excludes %v", got)
	}
}
