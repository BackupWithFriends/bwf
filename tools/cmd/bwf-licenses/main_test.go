package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeModule makes a module directory with the given files.
func fakeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type mod = struct {
	Path    string
	Version string
	Dir     string
	Main    bool
	Replace *struct{ Path, Version, Dir string }
}

func pkg(path, version, dir string) listedPackage {
	p := listedPackage{ImportPath: path + "/pkg"}
	p.Module = &mod{Path: path, Version: version, Dir: dir}
	return p
}

// TestModules: the table decides; an unknown module, or one without a
// licence file (a NOTICE alone is not enough), fails with its name;
// standard and main packages are skipped; NOTICE files are kept.
func TestModules(t *testing.T) {
	good := fakeModule(t, map[string]string{"LICENSE": "MIT text", "NOTICE": "notice", "README": "no"})
	main := listedPackage{ImportPath: "github.com/backupwithfriends/bwf/cmd/bwfd"}
	main.Module = &mod{Path: "github.com/backupwithfriends/bwf", Main: true}
	std := listedPackage{ImportPath: "fmt", Standard: true}

	mods, err := modules([]listedPackage{main, std, pkg("golang.org/x/sys", "v0.50.0", good), pkg("golang.zx2c4.com/wireguard", "v0", good)})
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 2 || mods[0].Path != "golang.org/x/sys" || mods[0].License != "BSD-3-Clause" ||
		mods[1].License != "MIT" || len(mods[0].Files) != 2 || mods[0].Files[1].Name != "NOTICE" {
		t.Fatalf("modules = %+v", mods)
	}

	if _, err := modules([]listedPackage{pkg("example.com/unknown", "v1", good)}); err == nil ||
		!strings.Contains(err.Error(), "example.com/unknown") || !strings.Contains(err.Error(), "not in bwf-licenses' table") {
		t.Errorf("unknown module: %v", err)
	}
	noticeOnly := fakeModule(t, map[string]string{"NOTICE": "n"})
	if _, err := modules([]listedPackage{pkg("gvisor.dev/gvisor", "v0", noticeOnly)}); err == nil ||
		!strings.Contains(err.Error(), "gvisor.dev/gvisor") || !strings.Contains(err.Error(), "no LICENSE") {
		t.Errorf("no licence file: %v", err)
	}
	r := pkg("gvisor.dev/gvisor", "v0", good)
	r.Module.Replace = &struct{ Path, Version, Dir string }{"example.com/fork", "v1", good}
	if _, err := modules([]listedPackage{r}); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Errorf("replace: %v", err)
	}
}

// TestNoticesAndCopyright: the notices carry the Go licence, every
// module's texts and restic's; the Debian copyright names every module
// and licence and has a standalone paragraph for each licence named.
func TestNoticesAndCopyright(t *testing.T) {
	mods := []module{
		{Path: "fyne.io/systray", Version: "v1.12.2", License: "Apache-2.0", Files: []file{{"LICENSE", []byte("Apache text\n")}}},
		{Path: "golang.org/x/sys", Version: "v0.50.0", License: "BSD-3-Clause", Files: []file{{"LICENSE", []byte("BSD3 text")}}},
	}
	n := string(notices("go1.27.4", []byte("Go licence\n"), mods, "0.18.1", []byte("restic licence\n")))
	for _, want := range []string{"The Go programming language, go1.27.4 (BSD-3-Clause)", "Go licence",
		"fyne.io/systray v1.12.2 (Apache-2.0)", "Apache text", "golang.org/x/sys v0.50.0 (BSD-3-Clause)", "BSD3 text",
		"restic 0.18.1 (BSD-2-Clause)", "restic licence"} {
		if !strings.Contains(n, want) {
			t.Errorf("notices lack %q", want)
		}
	}
	c := string(debianCopyright([]byte("MIT text\n\nmore\n"), []byte("Go licence\n"), mods, []byte("restic licence\n")))
	for _, want := range []string{"Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/",
		"License: MIT and Apache-2.0 and BSD-3-Clause\n", " fyne.io/systray v1.12.2: Apache-2.0\n",
		"Files: usr/libexec/bwf/restic\n", "License: BSD-2-Clause\n restic licence\n", "License: MIT\n MIT text\n .\n more\n",
		"License: Apache-2.0\n On Debian systems", "License: BSD-3-Clause\n Go licence\n .\n The golang.org/x modules"} {
		if !strings.Contains(c, want) {
			t.Errorf("copyright lacks %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "common-licenses/BSD") {
		t.Error("copyright points at the deprecated common-licenses/BSD")
	}
	if !strings.HasSuffix(c, "\n") || strings.HasSuffix(c, "\n\n") {
		t.Error("copyright must end with exactly one newline")
	}
}
