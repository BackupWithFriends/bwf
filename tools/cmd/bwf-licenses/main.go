// Command bwf-licenses writes the third-party licence notices for the
// release binaries (contracts §27.13.3): THIRD_PARTY_LICENSES.txt and,
// for the Debian package, a machine-readable copyright file.
//
//	bwf-licenses -goos OS -goarch ARCH [-cgo] -o THIRD_PARTY_LICENSES.txt
//	             [-debian-copyright FILE] [-bwf-license LICENSE]
//	             [-restic-license FILE -restic-version V] PACKAGE...
//
// It runs "go list -deps -json PACKAGE..." in the current directory (the
// bwf source tree) for GOOS/GOARCH with CGO_ENABLED=0 (=1 with -cgo, for
// bwf-tray on macOS, which build-pkg.sh builds with cgo), and writes:
//
//   - the Go toolchain's LICENSE ($GOROOT/LICENSE: the runtime and the
//     standard library are in every binary);
//   - for each module linked (sorted by path): its path, version, SPDX
//     licence from the table below, and the full text of every LICENSE*,
//     LICENCE*, COPYING* and NOTICE* file at the module's root;
//   - restic's licence, when -restic-license is given (the artifact
//     bundles restic).
//
// The table is the reviewed record (DECISIONS.md "Dependencies"): a
// linked module not in it, or one with no licence file, fails with its
// name. Recognising licence texts is not attempted.
//
// Standard library only. It reads the module cache and writes only the
// files named by -o and -debian-copyright.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// licenses maps each module that may be linked into a release binary to
// its SPDX licence. A path ending in "/" matches every module below it.
// Keep in step with DECISIONS.md "Dependencies".
var licenses = map[string]string{
	"golang.zx2c4.com/wireguard":     "MIT",
	"golang.zx2c4.com/wintun":        "MIT", // wireguard-go's tun package on Windows
	"gvisor.dev/gvisor":              "Apache-2.0",
	"github.com/google/btree":        "Apache-2.0", // through gVisor
	"golang.org/x/":                  "BSD-3-Clause",
	"github.com/restic/rest-server":  "BSD-2-Clause",
	"github.com/minio/sha256-simd":   "Apache-2.0",
	"github.com/klauspost/cpuid/v2":  "MIT",
	"github.com/miolini/datacounter": "MIT",
	"fyne.io/systray":                "Apache-2.0",
	"github.com/godbus/dbus/v5":      "BSD-2-Clause",
}

// spdx is the table's licence for a module path, or "".
func spdx(path string) string {
	if l, ok := licenses[path]; ok {
		return l
	}
	for prefix, l := range licenses {
		if strings.HasSuffix(prefix, "/") && strings.HasPrefix(path, prefix) {
			return l
		}
	}
	return ""
}

// module is one linked module.
type module struct {
	Path, Version, Dir string
	License            string // SPDX, from the table
	Files              []file // licence and notice files at its root
}

type file struct {
	Name string
	Text []byte
}

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "bwf-licenses:", err)
		os.Exit(1)
	}
}

func run(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("bwf-licenses", flag.ContinueOnError)
	fs.SetOutput(stderr)
	goos := fs.String("goos", "", "GOOS of the binaries")
	goarch := fs.String("goarch", "", "GOARCH of the binaries")
	out := fs.String("o", "", "THIRD_PARTY_LICENSES.txt to write")
	deb := fs.String("debian-copyright", "", "also write a Debian machine-readable copyright file here")
	bwfLicense := fs.String("bwf-license", "LICENSE", "bwf's own LICENSE (for -debian-copyright)")
	resticLicense := fs.String("restic-license", "", "restic's LICENSE, when the artifact bundles restic")
	resticVersion := fs.String("restic-version", "", "the bundled restic's version")
	cgo := fs.Bool("cgo", false, "list the packages as built with CGO_ENABLED=1")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *goos == "" || *goarch == "" || *out == "" || fs.NArg() == 0 {
		return errors.New("usage: bwf-licenses -goos OS -goarch ARCH -o FILE [-debian-copyright FILE] [-restic-license FILE -restic-version V] PACKAGE...")
	}
	if (*resticLicense == "") != (*resticVersion == "") {
		return errors.New("-restic-license and -restic-version go together")
	}
	listed, err := goList(*goos, *goarch, *cgo, fs.Args())
	if err != nil {
		return err
	}
	mods, err := modules(listed)
	if err != nil {
		return err
	}
	goroot, err := goEnv("GOROOT")
	if err != nil {
		return err
	}
	goLicense, err := os.ReadFile(filepath.Join(goroot, "LICENSE"))
	if err != nil {
		return fmt.Errorf("the Go toolchain's licence: %w", err)
	}
	goVersion, err := goEnv("GOVERSION")
	if err != nil {
		return err
	}
	var restic []byte
	if *resticLicense != "" {
		if restic, err = os.ReadFile(*resticLicense); err != nil {
			return err
		}
	}
	text := notices(goVersion, goLicense, mods, *resticVersion, restic)
	if err := os.WriteFile(*out, text, 0o644); err != nil {
		return err
	}
	if *deb != "" {
		own, err := os.ReadFile(*bwfLicense)
		if err != nil {
			return err
		}
		if restic == nil {
			return errors.New("-debian-copyright needs -restic-license (the package bundles restic)")
		}
		if err := os.WriteFile(*deb, debianCopyright(own, goLicense, mods, restic), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// listedPackage is the part of "go list -json" output used here.
type listedPackage struct {
	ImportPath string
	Standard   bool
	Module     *struct {
		Path    string
		Version string
		Dir     string
		Main    bool
		Replace *struct{ Path, Version, Dir string }
	}
}

// goList runs go list -deps -json for the packages.
func goList(goos, goarch string, cgo bool, pkgs []string) ([]listedPackage, error) {
	cmd := exec.Command("go", append([]string{"list", "-deps", "-json"}, pkgs...)...)
	c := "0"
	if cgo {
		c = "1"
	}
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED="+c)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %v: %s", err, errb.String())
	}
	var list []listedPackage
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var p listedPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list output: %w", err)
		}
		list = append(list, p)
	}
	return list, nil
}

func goEnv(name string) (string, error) {
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w", name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// modules is the sorted set of non-main modules the packages belong to,
// each checked against the table and with its licence files read.
func modules(list []listedPackage) ([]module, error) {
	seen := map[string]module{}
	for _, p := range list {
		if p.Standard || p.Module == nil || p.Module.Main {
			continue
		}
		m := module{Path: p.Module.Path, Version: p.Module.Version, Dir: p.Module.Dir}
		if r := p.Module.Replace; r != nil {
			// A replace directive (bwf has none) would change the code
			// linked: refuse rather than guess its licence.
			return nil, fmt.Errorf("module %s is replaced by %s %s: review its licence and extend bwf-licenses", m.Path, r.Path, r.Version)
		}
		seen[m.Path] = m
	}
	var mods []module
	for _, m := range seen {
		m.License = spdx(m.Path)
		if m.License == "" {
			return nil, fmt.Errorf("module %s %s is linked but not in bwf-licenses' table: review its licence, add a DECISIONS.md line, then add it to the table", m.Path, m.Version)
		}
		files, err := licenseFiles(m.Dir)
		if err != nil {
			return nil, fmt.Errorf("module %s: %w", m.Path, err)
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("module %s %s has no LICENSE, LICENCE or COPYING file at its root", m.Path, m.Version)
		}
		m.Files = files
		mods = append(mods, m)
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Path < mods[j].Path })
	return mods, nil
}

// licenseFiles reads the LICENSE*, LICENCE*, COPYING* and NOTICE* files
// at dir's root, sorted by name. At least one that is not a NOTICE must
// exist for the module to pass (checked by the caller via len, so a
// NOTICE alone is refused here).
func licenseFiles(dir string) ([]file, error) {
	if dir == "" {
		return nil, errors.New("not in the module cache (run go mod download)")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []file
	hasLicense := false
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		up := strings.ToUpper(e.Name())
		isLicense := strings.HasPrefix(up, "LICENSE") || strings.HasPrefix(up, "LICENCE") || strings.HasPrefix(up, "COPYING")
		if !isLicense && !strings.HasPrefix(up, "NOTICE") {
			continue
		}
		hasLicense = hasLicense || isLicense
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		files = append(files, file{Name: e.Name(), Text: b})
	}
	if !hasLicense {
		return nil, nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

const rule = "================================================================================\n"

// notices is the THIRD_PARTY_LICENSES.txt text.
func notices(goVersion string, goLicense []byte, mods []module, resticVersion string, restic []byte) []byte {
	var b bytes.Buffer
	b.WriteString("Third-party software in this distribution of bwf (Backup With Friends)\n\n")
	b.WriteString("bwf's own licence is in LICENSE. The programs contain the Go runtime and\n")
	b.WriteString("standard library and the Go modules listed below")
	if restic != nil {
		b.WriteString("; restic is shipped\nunmodified as a separate program")
	}
	b.WriteString(". Each entry gives the\nlicence (SPDX) and the full text of its licence and notice files.\n\n")
	fmt.Fprintf(&b, "%sThe Go programming language, %s (BSD-3-Clause)\n%s\n", rule, goVersion, rule)
	writeText(&b, goLicense)
	for _, m := range mods {
		fmt.Fprintf(&b, "%s%s %s (%s)\n%s", rule, m.Path, m.Version, m.License, rule)
		for _, f := range m.Files {
			fmt.Fprintf(&b, "\n--- %s\n\n", f.Name)
			writeText(&b, f.Text)
		}
		b.WriteString("\n")
	}
	if restic != nil {
		fmt.Fprintf(&b, "%srestic %s (BSD-2-Clause), shipped as a separate program\n%s\n", rule, resticVersion, rule)
		writeText(&b, restic)
	}
	return b.Bytes()
}

// writeText writes t with exactly one final newline.
func writeText(b *bytes.Buffer, t []byte) {
	b.Write(bytes.TrimRight(t, "\n"))
	b.WriteString("\n")
}

// debianCopyright is a Debian machine-readable copyright file (format
// 1.0): bwf (MIT) for everything, restic (BSD-2-Clause) for the bundled
// program, and the licences of the Go modules linked into /usr/bin, each
// listed in a comment; standalone License paragraphs carry the texts.
// The BSD-3-Clause paragraph is the Go toolchain's LICENSE (the standard
// library is in every program), not a pointer to
// /usr/share/common-licenses/BSD, which Debian deprecates (lintian
// copyright-refers-to-deprecated-bsd-license-file).
func debianCopyright(own, goLicense []byte, mods []module, restic []byte) []byte {
	var b bytes.Buffer
	b.WriteString("Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/\n")
	b.WriteString("Upstream-Name: bwf\n")
	b.WriteString("Upstream-Contact: Backup With Friends <packages@backupwithfriends.com>\n")
	b.WriteString("Source: https://backupwithfriends.com/\n")
	b.WriteString("Comment: The full licence and notice texts of every Go module linked into\n")
	b.WriteString(" the programs are in /usr/share/doc/bwf/THIRD_PARTY_LICENSES.txt.\n\n")

	// The licences of the linked modules, MIT (bwf's own) first.
	set := map[string]bool{}
	for _, m := range mods {
		set[m.License] = true
	}
	lics := []string{"MIT"}
	for _, l := range sortedKeys(set) {
		if l != "MIT" {
			lics = append(lics, l)
		}
	}

	b.WriteString("Files: *\n")
	b.WriteString("Copyright: Backup With Friends contributors\n")
	b.WriteString("License: MIT\n\n")

	b.WriteString("Files: usr/bin/*\n")
	b.WriteString("Copyright: Backup With Friends contributors\n")
	b.WriteString(" The Go Authors\n")
	b.WriteString(" the authors of the Go modules listed below\n")
	b.WriteString("License: " + strings.Join(lics, " and ") + "\n")
	b.WriteString("Comment: The programs are bwf (MIT) statically linked with the Go\n")
	b.WriteString(" standard library (BSD-3-Clause) and these modules:\n")
	for _, m := range mods {
		fmt.Fprintf(&b, " %s %s: %s\n", m.Path, m.Version, m.License)
	}
	b.WriteString("\n")

	b.WriteString("Files: usr/libexec/bwf/restic\n")
	b.WriteString("Copyright: Alexander Neumann and the restic contributors\n")
	b.WriteString("License: BSD-2-Clause\n")
	b.WriteString("Comment: restic, shipped unmodified as a separate program.\n\n")

	// A standalone paragraph for every licence named above (the Go
	// standard library is BSD-3-Clause, restic BSD-2-Clause).
	all := map[string]bool{"BSD-2-Clause": true, "BSD-3-Clause": true}
	for _, l := range lics {
		all[l] = true
	}
	names := sortedKeys(all)
	for _, l := range names {
		b.WriteString("License: " + l + "\n")
		switch l {
		case "MIT":
			b.Write(debText(own))
		case "BSD-2-Clause":
			b.Write(debText(restic))
		case "Apache-2.0":
			b.WriteString(" On Debian systems, the complete text of the Apache License, Version 2.0\n")
			b.WriteString(" can be found in /usr/share/common-licenses/Apache-2.0.\n")
		case "BSD-3-Clause":
			b.Write(debText(goLicense))
			b.WriteString(" .\n The golang.org/x modules carry the same terms; their own texts are\n")
			b.WriteString(" in /usr/share/doc/bwf/THIRD_PARTY_LICENSES.txt.\n")
		default:
			b.WriteString(" See /usr/share/doc/bwf/THIRD_PARTY_LICENSES.txt.\n")
		}
		b.WriteString("\n")
	}
	return append(bytes.TrimRight(b.Bytes(), "\n"), '\n')
}

func sortedKeys(m map[string]bool) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// debText formats a licence text as a copyright-file field body: each
// line indented by one space, empty lines as " .".
func debText(t []byte) []byte {
	var b bytes.Buffer
	for _, line := range strings.Split(strings.TrimRight(string(t), "\n"), "\n") {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			b.WriteString(" .\n")
			continue
		}
		b.WriteString(" " + line + "\n")
	}
	return b.Bytes()
}
