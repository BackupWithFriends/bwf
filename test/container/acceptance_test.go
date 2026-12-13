//go:build container

package container

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/testnet"
)

// The M8 acceptance test (contracts §27.15.3; plan §17 M8 "done when": a
// fresh machine goes from docker run to a completed backup by following
// the guide alone). The guide is the script: every command below is a
// line of a fenced sh block of docs/user-guide.md (or, for the
// meeting point, docs/self-hosting.md), run after the substitutions of
// subst, with no shell.

// The guide's commands, verbatim. The test fails, naming the line, when
// the guide no longer contains one.
const (
	gLoad        = "docker load -i bwf-VERSION-linux-ARCH.docker.tar"
	gRunHost     = "docker run -d --name bwf --network host -e TZ=Europe/Berlin -v bwf-data:/data -v /srv/photos:/srv/photos:ro -v /srv/bwf-restore:/restore --restart unless-stopped IMAGE"
	gRunBridge   = "docker run -d --name bwf -e TZ=Europe/Berlin -p 41820:41820/udp -p 8420:8420 -v bwf-data:/data -v /srv/photos:/srv/photos:ro -v /srv/bwf-restore:/restore --restart unless-stopped IMAGE"
	gStatus      = "docker exec bwf bwf status"
	gWeb         = "docker exec bwf bwf web"
	gLogs        = "docker logs bwf"
	gWebToken    = "docker exec bwf bwf web token"
	gDisplayName = `docker exec bwf bwf settings --display-name "Server A"`
	gInvite      = "docker exec bwf bwf invite --quota 10G"
	gAccept      = "docker exec -i bwf bwf accept --quota 10G"
	gSetCreate   = "docker exec bwf bwf set create --label Photos --source /srv/photos --to FRIEND"
	gSetRun      = "docker exec bwf bwf set run Photos"
	gRestore     = "docker exec bwf bwf restore Photos --from FRIEND --target /restore/photos --wait"
	gRecovery    = "docker exec bwf bwf recovery show"

	// docs/self-hosting.md, "Option C: the Docker image".
	gRvLoad   = "docker load -i bwf-rendezvous-VERSION-linux-ARCH.docker.tar"
	gRvHost   = "docker run -d --name bwf-rendezvous --network host --restart unless-stopped IMAGE --http 127.0.0.1:8080 --trusted-proxies 127.0.0.1/32"
	gRvBridge = "docker run -d --name bwf-rendezvous -p 8080:8080 -p 41821:41821/udp -p 41822:41822/udp --restart unless-stopped IMAGE"
)

// box is one server: a container following the guide.
type box struct {
	name    string // the container (the guide's "bwf")
	volume  string // its volume (the guide's "bwf-data")
	display string // its display name ("Server A", "Server B")
}

// subst is the fixed substitution table (contracts §27.15.3). Each entry
// is either a placeholder the guide itself explains, or a name the test
// must make unique, or a port the engine must choose; additions are made
// to "docker run" only.
type subst struct {
	image   string // IMAGE: the tag "docker load" printed
	file    string // the file name in "docker load -i": the archive's path
	b       *box   // "bwf" as container name, "bwf-data", "Server A" (its own name)
	rv      string // "bwf-rendezvous" as container name
	friend  string // FRIEND: the other server's display name
	src     string // the host side of "-v /srv/photos:/srv/photos:ro"
	restore string // the host side of "-v /srv/bwf-restore:/restore"
	network string // added to docker run: --network NET (bridge tests)
	rvURL   string // added to docker run: -e BWF_RENDEZVOUS=URL (servers)
	// Host networking only (two servers and a meeting point on one machine;
	// a server on its own machine needs none of these):
	env     []string          // added -e variables (BWF_UDP_PORT=0, BWF_WEB=ADDR:PORT)
	rvArgs  map[string]string // meeting point argument replacements (--http ADDR:8080)
	rvExtra []string          // added meeting point arguments (--echo-ports 0,0)
}

// apply turns a guide line into the argv the test runs.
func (s subst) apply(t *testing.T, line string) []string {
	t.Helper()
	args, err := split(line)
	if err != nil {
		t.Fatal(err)
	}
	if args[0] != "docker" {
		t.Fatalf("not a docker command: %s", line)
	}
	out := []string{"docker"}
	sub := ""
	if len(args) > 1 {
		sub = args[1]
	}
	containerNext := false // the next non-flag argument names a container
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case i == 1:
			out = append(out, a)
			switch a {
			case "exec", "logs", "stop", "rm", "port":
				containerNext = true
			case "run":
				// The additions: on the test's network, at the test's
				// meeting point.
				if s.network != "" {
					out = append(out, "--network", s.network)
				}
				if s.rvURL != "" {
					out = append(out, "-e", "BWF_RENDEZVOUS="+s.rvURL)
				}
				for _, e := range s.env {
					out = append(out, "-e", e)
				}
			}
			continue
		case containerNext && strings.HasPrefix(a, "-"):
			out = append(out, a)
			continue
		case containerNext:
			containerNext = false
			out = append(out, s.container(t, a))
			continue
		case a == "--name":
			out = append(out, a, s.container(t, args[i+1]))
			i++
			continue
		case a == "-p":
			// The engine picks a free host port on loopback (no
			// probe-then-release); "docker port" reports it.
			_, ctr, ok := strings.Cut(args[i+1], ":")
			if !ok {
				t.Fatalf("unexpected -p %s", args[i+1])
			}
			out = append(out, a, "127.0.0.1::"+ctr)
			i++
			continue
		case a == "-v" && strings.HasPrefix(args[i+1], "bwf-data:"):
			out = append(out, a, s.b.volume+strings.TrimPrefix(args[i+1], "bwf-data"))
			i++
			continue
		case a == "-v" && strings.HasPrefix(args[i+1], "/srv/photos:"):
			out = append(out, a, s.src+strings.TrimPrefix(args[i+1], "/srv/photos"))
			i++
			continue
		case sub == "load" && a == "-i":
			out = append(out, a, s.file)
			i++
			continue
		case a == "-v" && strings.HasPrefix(args[i+1], "/srv/bwf-restore:"):
			if s.restore == "" {
				t.Fatalf("no host folder for %s", args[i+1])
			}
			out = append(out, a, s.restore+strings.TrimPrefix(args[i+1], "/srv/bwf-restore"))
			i++
			continue
		case a == "IMAGE":
			out = append(out, s.image)
			if s.rv != "" {
				// The meeting point's own arguments follow the image.
				for _, r := range args[i+1:] {
					if v, ok := s.rvArgs[r]; ok {
						r = v
					}
					out = append(out, r)
				}
				out = append(out, s.rvExtra...)
				return out
			}
			continue
		case a == "FRIEND":
			out = append(out, s.friend)
			continue
		case a == "Server A" && s.b != nil:
			out = append(out, s.b.display)
			continue
		}
		out = append(out, a)
	}
	return out
}

// container maps the guide's container names.
func (s subst) container(t *testing.T, n string) string {
	t.Helper()
	switch {
	case n == "bwf" && s.b != nil:
		return s.b.name
	case n == "bwf-rendezvous" && s.rv != "":
		return s.rv
	}
	t.Fatalf("unexpected container name %q", n)
	return ""
}

// ---- images ----

// images are the loaded image tags, shared by the tests (loaded once with
// the guides' own "docker load" commands).
var images struct {
	once      sync.Once
	dir       string // the dist images directory
	box, rv   string
	err       error
	buildLogs string
}

// hostArch is the engine's architecture in Go's names.
func hostArch() string { return runtime.GOARCH }

// loadImages loads the server and meeting point images with the guides'
// commands, once for every test.
func loadImages(t *testing.T) (boxImage, rvImage string) {
	t.Helper()
	ug := loadGuide(t, "docs/user-guide.md", "BWF_USER_GUIDE")
	sh := loadGuide(t, "docs/self-hosting.md", "")
	images.once.Do(func() {
		load := func(g *guide, line, file string) (string, error) {
			argv := subst{file: file}.apply(t, g.cmd(t, line))
			r := run(10*time.Minute, "", argv...)
			if r.err != nil {
				return "", fmt.Errorf("%s: %v %s", strings.Join(argv, " "), r.err, r.stderr)
			}
			m := regexp.MustCompile(`Loaded image(?:\(s\))?: (\S+)`).FindStringSubmatch(r.stdout + r.stderr)
			if m == nil {
				return "", fmt.Errorf("docker load printed no image name: %s", r.stdout)
			}
			return m[1], nil
		}
		find := func(pattern string) string {
			m, _ := filepath.Glob(filepath.Join(images.dir, pattern))
			if len(m) != 1 {
				images.err = fmt.Errorf("%d files match %s in %s", len(m), pattern, images.dir)
				return ""
			}
			return m[0]
		}
		boxFile := find("bwf-[0-9]*-linux-" + hostArch() + ".docker.tar")
		rvFile := find("bwf-rendezvous-*-linux-" + hostArch() + ".docker.tar")
		if images.err != nil {
			return
		}
		if images.box, images.err = load(ug, gLoad, boxFile); images.err != nil {
			return
		}
		images.rv, images.err = load(sh, gRvLoad, rvFile)
	})
	if images.err != nil {
		t.Fatal(images.err)
	}
	return images.box, images.rv
}

// dist is the release's dist/VERSION directory the tests use: built by
// TestMain with scripts/release.sh, or given as BWF_TEST_DIST_DIR (a
// directory a release run made; harness option, so that a test run need
// not rebuild).
var dist string

// TestMain builds what the selected tests need with the release script
// (the images for the acceptance tests, the .deb and .rpm for the
// package test), runs the tests, and removes the images it loaded.
func TestMain(m *testing.M) {
	testnet.SetDefaultParallel(4, 4)
	if err := setup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	dist = os.Getenv("BWF_TEST_DIST_DIR")
	var tmp string
	if steps := neededSteps(); dist == "" && steps != "" {
		var err error
		tmp, err = os.MkdirTemp("", "bwf-ct-dist")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		args := []string{"--only", "source,binaries," + steps, "--arch", hostArch(), "--out", tmp}
		// A working tree with changes builds as a .dirty version (the
		// tracked files only).
		if out, _ := exec.Command("git", "-C", repoRoot, "status", "--porcelain", "--untracked-files=no").Output(); len(out) > 0 {
			args = append(args, "--allow-dirty")
		}
		cmd := exec.Command(filepath.Join(repoRoot, "scripts", "release.sh"), args...)
		cmd.Env = append(os.Environ(), "BWF_REL_PREFIX="+strings.TrimSuffix(prefix, "-")+"-rel")
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "scripts/release.sh:", err)
			os.RemoveAll(tmp)
			os.Exit(1)
		}
		dirs, _ := filepath.Glob(filepath.Join(tmp, "*", "SHA256SUMS"))
		if len(dirs) != 1 {
			fmt.Fprintln(os.Stderr, "no release in", tmp)
			os.RemoveAll(tmp)
			os.Exit(1)
		}
		dist = filepath.Dir(dirs[0])
	}
	images.dir = filepath.Join(dist, "images")
	code := m.Run()
	for _, img := range []string{images.box, images.rv} {
		if img != "" {
			run(time.Minute, "", "docker", "rmi", img)
		}
	}
	if tmp != "" {
		os.RemoveAll(tmp)
	}
	os.Exit(code)
}

// neededSteps are the release steps the selected tests need: "images"
// for the acceptance tests, "deb,rpm" for the package test.
func neededSteps() string {
	sel := func(string) bool { return true }
	for _, a := range os.Args {
		if v, ok := strings.CutPrefix(a, "-test.run="); ok {
			re := regexp.MustCompile(v)
			sel = func(name string) bool { return re.MatchString(name) }
		}
	}
	var steps []string
	if sel("TestAcceptance") || sel("TestAcceptanceHostNetwork") || sel("TestImageArbitraryUser") || sel("TestImageRestoreDir") {
		steps = append(steps, "images")
	}
	if sel("TestPackages") {
		steps = append(steps, "deb", "rpm")
	}
	return strings.Join(steps, ",")
}

// ---- the source tree ----

// sourceTree makes the files to back up: nested directories, a name with
// spaces, an empty file, 8 MiB of random bytes and a unique marker inside
// several text files; files 0644 and directories 0755, so that uid 65532
// reads them through the bind mount. It returns the directory, the
// marker, and the file names that must never appear on the friend's server.
func sourceTree(t *testing.T) (dir, marker string, names []string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tag := fmt.Sprintf("%016x", rand.Uint64())
	marker = "bwf-marker-" + tag
	files := map[string][]byte{
		"holiday-" + tag + "/beach " + tag + ".txt":     []byte("sand and " + marker + "\n"),
		"holiday-" + tag + "/deep/notes-" + tag + ".md": []byte("# notes\n" + marker + "\n"),
		"empty-" + tag:           nil,
		"letter-" + tag + ".txt": []byte("dear friend, " + marker + "\n"),
	}
	big := make([]byte, 8<<20)
	for i := range big {
		big[i] = byte(rand.Uint32())
	}
	files["random-"+tag+".bin"] = big
	for rel, b := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, 0o644)
		names = append(names, filepath.Base(rel))
	}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o755)
			if p != dir {
				names = append(names, d.Name())
			}
		}
		return nil
	})
	return dir, marker, names
}

// treeDigest maps each relative path to its mode and SHA-256.
func treeDigest(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		v := fi.Mode().String()
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			v += " " + hex.EncodeToString(sum[:])
		}
		m[rel] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// ---- waiting and reading state ----

// world is one test's containers, for logs on failure.
type world struct {
	t     *testing.T
	boxes []*box
	rv    string
}

// logs returns every container's "docker logs".
func (w *world) logs() string {
	var b strings.Builder
	for _, c := range append([]string{w.rv}, names(w.boxes)...) {
		if c == "" {
			continue
		}
		r := run(time.Minute, "", "docker", "logs", c)
		fmt.Fprintf(&b, "\n----- docker logs %s\n%s%s", c, r.stdout, r.stderr)
	}
	return b.String()
}

func names(bs []*box) []string {
	var n []string
	for _, b := range bs {
		n = append(n, b.name)
	}
	return n
}

// waitFor polls cond every 2 s until it returns "" or the time is up;
// then it fails with every container's logs.
func (w *world) waitFor(what string, limit time.Duration, cond func() string) {
	w.t.Helper()
	deadline := time.Now().Add(limit)
	last := ""
	for {
		if last = cond(); last == "" {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("waited %v for %s; last: %s\n%s", limit, what, last, w.logs())
		}
		time.Sleep(2 * time.Second)
	}
}

// statusJSON reads "bwf status --json" (reading state between guide steps
// is allowed).
func statusJSON(b *box) (localapi.Status, error) {
	var st localapi.Status
	r := run(time.Minute, "", "docker", "exec", b.name, "bwf", "status", "--json")
	if r.err != nil {
		return st, fmt.Errorf("%v %s", r.err, r.stderr)
	}
	return st, json.Unmarshal([]byte(r.stdout), &st)
}

// setJSON reads "bwf set show Photos --json".
func setJSON(b *box) (localapi.Set, error) {
	var s localapi.Set
	r := run(time.Minute, "", "docker", "exec", b.name, "bwf", "set", "show", "Photos", "--json")
	if r.err != nil {
		return s, fmt.Errorf("%v %s", r.err, r.stderr)
	}
	return s, json.Unmarshal([]byte(r.stdout), &s)
}

// connected waits until b's status shows its one friend connected.
func (w *world) connected(b *box) {
	w.t.Helper()
	w.waitFor(b.display+" connected to its friend", 5*time.Minute, func() string {
		st, err := statusJSON(b)
		if err != nil {
			return err.Error()
		}
		if len(st.Partners) != 1 || st.Partners[0].Connection != localapi.Connected {
			return fmt.Sprintf("friends %+v", st.Partners)
		}
		return ""
	})
}

// backedUpAndMirrored waits until the set's run succeeded and its mirror
// on the friend's server is up to date with that snapshot.
func (w *world) backedUpAndMirrored(b *box) localapi.Set {
	w.t.Helper()
	var set localapi.Set
	w.waitFor("the backup and its mirror on the friend's server", 10*time.Minute, func() string {
		s, err := setJSON(b)
		if err != nil {
			return err.Error()
		}
		set = s
		r := s.Run
		if r.LastSuccessAt.IsZero() || r.State != localapi.RunIdle || r.LastError != "" {
			return fmt.Sprintf("run %+v", r)
		}
		if len(s.Destinations) != 1 {
			return fmt.Sprintf("destinations %+v", s.Destinations)
		}
		m := &s.Destinations[0].Mirror
		if m.NewestSnapshotMirrored == "" || m.FilesBehind != 0 || m.LastCompleteAt.Before(r.LastSuccessAt) {
			return fmt.Sprintf("mirror %+v", *m)
		}
		return ""
	})
	return set
}

// ---- steps shared by the tests ----

// startBox runs a guide "docker run" line for b and waits until bwf
// answers in it.
func (w *world) startBox(g *guide, line string, s subst) {
	w.t.Helper()
	cleanupRm(w.t, "container", s.b.name)
	cleanupRm(w.t, "volume", s.b.volume)
	must(w.t, 2*time.Minute, "", s.apply(w.t, g.cmd(w.t, line))...)
	w.waitFor(s.b.display+" answers", 2*time.Minute, func() string {
		r := run(time.Minute, "", s.apply(w.t, g.cmd(w.t, gStatus))...)
		if r.err != nil {
			return r.stderr
		}
		return ""
	})
}

// pair names both servers and pairs them with the guide's commands, and
// returns the invite string (which must never appear in a log).
func (w *world) pair(g *guide, sa, sb subst) string {
	t := w.t
	t.Helper()
	for _, s := range []subst{sa, sb} {
		must(t, time.Minute, "", s.apply(t, g.cmd(t, gDisplayName))...)
	}
	out := must(t, time.Minute, "", sa.apply(t, g.cmd(t, gInvite))...)
	invite := regexp.MustCompile(`bwf1:\S+`).FindString(out)
	if invite == "" {
		t.Fatalf("no invite in:\n%s", out)
	}
	must(t, 6*time.Minute, invite+"\n", sb.apply(t, g.cmd(t, gAccept))...)
	w.connected(sa.b)
	w.connected(sb.b)
	return invite
}

// backup creates the guide's set on A for B and runs it.
func (w *world) backup(g *guide, sa subst) localapi.Set {
	t := w.t
	t.Helper()
	must(t, time.Minute, "", sa.apply(t, g.cmd(t, gSetCreate))...)
	must(t, time.Minute, "", sa.apply(t, g.cmd(t, gSetRun))...)
	return w.backedUpAndMirrored(sa.b)
}

// checkLogs: no log holds the invite or a sign-in link's token.
func (w *world) checkLogs(invite string) {
	w.t.Helper()
	l := w.logs()
	if strings.Contains(l, invite) {
		w.t.Error("a container log contains the invite string")
	}
	if strings.Contains(l, "?token=") || strings.Contains(l, "&token=") {
		w.t.Error("a container log contains a sign-in link's token")
	}
}

// ---- the tests ----

// TestAcceptance is the bridge-network run: from docker run to a backup
// that lands encrypted on the friend's server and restores byte-identical.
func TestAcceptance(t *testing.T) {
	t.Parallel()
	g := loadGuide(t, "docs/user-guide.md", "BWF_USER_GUIDE")
	sh := loadGuide(t, "docs/self-hosting.md", "")
	boxImage, rvImage := loadImages(t)

	// The test's network: --internal, so no server can reach the public
	// meeting point or anything else outside.
	netw := name("net")
	cleanupRm(t, "network", netw)
	must(t, time.Minute, "", "docker", "network", "create", "--internal", netw)

	w := &world{t: t}
	rv := subst{image: rvImage, rv: name("rv"), network: netw}
	w.rv = rv.rv
	cleanupRm(t, "container", rv.rv)
	must(t, 2*time.Minute, "", rv.apply(t, sh.cmd(t, gRvBridge))...)

	src, marker, srcNames := sourceTree(t)
	a := &box{name: name("a"), volume: name("a-data"), display: "Server A"}
	b := &box{name: name("b"), volume: name("b-data"), display: "Server B"}
	w.boxes = []*box{a, b}
	sa := subst{image: boxImage, b: a, friend: b.display, src: src, restore: restoreFolder(t),
		network: netw, rvURL: "http://" + rv.rv + ":8080"}
	sb := sa
	sb.b, sb.friend, sb.restore = b, a.display, restoreFolder(t)
	w.startBox(g, gRunBridge, sa)
	w.startBox(g, gRunBridge, sb)

	// The web UI answers HTTPS on the published port with the
	// certificate whose fingerprint "bwf web" prints.
	checkWeb(t, g, sa)

	// The setup token is in the log, as the guide says, and is the one
	// "bwf web token" prints.
	token := strings.TrimSpace(must(t, time.Minute, "", sa.apply(t, g.cmd(t, gWebToken))...))
	r := run(time.Minute, "", sa.apply(t, g.cmd(t, gLogs))...)
	if token == "" || !strings.Contains(r.stdout+r.stderr, "setup_token="+token) {
		t.Errorf("the setup token %q is not in docker logs", token)
	}

	invite := w.pair(g, sa, sb)
	set := w.backup(g, sa)

	// The recovery sheet prints its 42 words.
	sheet := must(t, time.Minute, "", sa.apply(t, g.cmd(t, gRecovery))...)
	var js localapi.RecoverySheet
	if err := json.Unmarshal([]byte(must(t, time.Minute, "", "docker", "exec", a.name, "bwf", "recovery", "show", "--json")), &js); err != nil {
		t.Fatal(err)
	}
	words := len(js.Final)
	for _, row := range js.Rows {
		words += len(row)
		for _, wd := range row {
			if !strings.Contains(sheet, wd) {
				t.Errorf("the printed sheet lacks the word %q", wd)
			}
		}
	}
	if words != 42 {
		t.Errorf("the sheet has %d words", words)
	}

	// On server B: A's restic repository for the set, and nothing readable.
	checkEncrypted(t, b, set.ID, marker, srcNames)

	// Restore from the friend with the guide's command: the files land
	// in the host folder mounted at /restore.
	must(t, 10*time.Minute, "", sa.apply(t, g.cmd(t, gRestore))...)
	// Each backed-up folder lands under its own name (contracts §19.12.1).
	got := treeDigest(t, filepath.Join(restoredOnHost(t, sa, "photos"), "photos"))
	want := treeDigest(t, src)
	if len(got) != len(want) {
		t.Errorf("restored %d entries, want %d", len(got), len(want))
	}
	for p, v := range want {
		if got[p] != v {
			t.Errorf("%s: restored %q, want %q", p, got[p], v)
		}
	}
	w.checkLogs(invite)
}

// restoreFolder makes the host side of the guide's "-v
// /srv/bwf-restore:/restore": a folder of mode 0755 owned by the
// container's user 65532, as the guide's "sudo install -d -o 65532 -g
// 65532 -m 0755 /srv/bwf-restore" makes it. With podman (rootless, as the
// suite runs) that is "podman unshare chown", 65532 of the engine's user
// namespace; at the end the folder is given back to the test's user
// (uid 0 there), so that it can be removed. Docker would need root for
// the chown: the folder is made writable by everyone instead and left
// behind if it cannot be removed.
func restoreFolder(t *testing.T) string {
	t.Helper()
	if filepath.Base(engine) != "podman" {
		dir, err := os.MkdirTemp("", "bwf-ct-restore")
		if err != nil {
			t.Fatal(err)
		}
		os.Chmod(dir, 0o777)
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Logf("cannot remove the restore folder (files of uid 65532): %v", err)
			}
		})
		return dir
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, time.Minute, "", "podman", "unshare", "chown", "65532:65532", dir)
	// Registered after TempDir's own cleanup, so it runs before it.
	t.Cleanup(func() { giveBack(t, dir) })
	return dir
}

// giveBack makes a restore folder the test user's again (podman only).
func giveBack(t *testing.T, dir string) {
	t.Helper()
	if r := run(time.Minute, "", "podman", "unshare", "chown", "-R", "0:0", dir); r.err != nil {
		t.Logf("podman unshare chown %s: %v %s", dir, r.err, r.stderr)
	}
}

// restoredOnHost returns where the test reads the restore into
// /restore/NAME of s's server. The files are in s.restore/NAME on the host,
// owned by 65532 and in a folder of mode 0700 (as the guide says, the
// user takes them over with chown): with podman the test does that too;
// with docker it copies them out with "docker cp" instead.
func restoredOnHost(t *testing.T, s subst, name string) string {
	t.Helper()
	p := filepath.Join(s.restore, name)
	if filepath.Base(engine) == "podman" {
		giveBack(t, s.restore)
		return p
	}
	out := filepath.Join(t.TempDir(), name)
	must(t, 5*time.Minute, "", "docker", "cp", s.b.name+":/restore/"+name, out)
	return out
}

// checkWeb: HTTPS on the published port answers 200 or 303 with the
// certificate whose SHA-256 fingerprint "bwf web" prints.
func checkWeb(t *testing.T, g *guide, s subst) {
	t.Helper()
	port := strings.TrimSpace(must(t, time.Minute, "", "docker", "port", s.b.name, "8420/tcp"))
	port = strings.Split(port, "\n")[0]
	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get("https://" + port + "/")
	if err != nil {
		t.Fatalf("web UI: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 303 {
		t.Errorf("web UI answered %d", resp.StatusCode)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		t.Fatal("no certificate")
	}
	sum := sha256.Sum256(resp.TLS.PeerCertificates[0].Raw)
	var parts []string
	for _, b := range sum {
		parts = append(parts, fmt.Sprintf("%02X", b))
	}
	fp := strings.Join(parts, ":")
	out := must(t, time.Minute, "", s.apply(t, g.cmd(t, gWeb))...)
	if !strings.Contains(out, fp) {
		t.Errorf("bwf web does not print the served certificate's fingerprint %s:\n%s", fp, out)
	}
}

// checkEncrypted exports b's volume and checks that it holds a restic
// repository for the set and that no file contains the marker or any
// source file name.
func checkEncrypted(t *testing.T, b *box, setID, marker string, srcNames []string) {
	t.Helper()
	dir := t.TempDir()
	tarFile := filepath.Join(dir, "volume.tar")
	must(t, 5*time.Minute, "", "docker", "volume", "export", b.volume, "-o", tarFile)
	root := filepath.Join(dir, "v")
	os.Mkdir(root, 0o700)
	must(t, 5*time.Minute, "", "tar", "-xf", tarFile, "-C", root)
	repos, _ := filepath.Glob(filepath.Join(root, "repos", "*", "sets", setID))
	if len(repos) != 1 {
		t.Fatalf("no repository for set %s in %s's volume", setID, b.display)
	}
	for _, p := range []string{"config", "keys", "data", "snapshots"} {
		if _, err := os.Stat(filepath.Join(repos[0], p)); err != nil {
			t.Errorf("the repository lacks %s: %v", p, err)
		}
	}
	needles := append([]string{marker}, srcNames...)
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("read %s: %v", p, err)
			return nil
		}
		for _, n := range needles {
			if bytes.Contains(raw, []byte(n)) || strings.Contains(p, n) {
				t.Errorf("%s on %s's server contains %q in the clear", strings.TrimPrefix(p, root), b.display, n)
			}
		}
		return nil
	})
}

// TestAcceptanceHostNetwork: the guide's host-networking commands for both
// servers and the meeting point. Two servers and a meeting point share this host's
// network here, so (docs/dev/testing.md) the servers get BWF_UDP_PORT=0 and
// BWF_WEB=ADDR:PORT with a loopback address of their own from
// internal/testnet and a free port (not 8420: a program of the host may
// listen on *:8420, which a 127.x.y.z:8420 would meet), and one added command, bwf settings --forwarder-bind
// ADDR (no variable sets the forwarder's address). A server alone on its
// machine needs none of these. Steps: pair, the set, its mirror.
//
// The meeting point does not get a loopback address (contracts §27.15.3 says
// it does; deviation): a server installs no friend address on loopback
// (daemon.Config.AcceptLoopbackPeers, which no flag or variable sets), and
// the address the meeting point observes is the one the servers then try. So it
// listens on this host's own outbound address (outboundAddr), with --http
// ADDR:0 --echo-ports 0,0 (ports the kernel picks; it prints the HTTP
// address it bound). Its HTTP port is open there for the test's few
// minutes; the servers' UDP ports are on every address anyway, as with the
// guide's command.
func TestAcceptanceHostNetwork(t *testing.T) {
	t.Parallel()
	g := loadGuide(t, "docs/user-guide.md", "BWF_USER_GUIDE")
	sh := loadGuide(t, "docs/self-hosting.md", "")
	boxImage, rvImage := loadImages(t)

	w := &world{t: t}
	host := outboundAddr(t)
	rv := subst{image: rvImage, rv: name("rv"),
		rvArgs:  map[string]string{"127.0.0.1:8080": net.JoinHostPort(host, "0")},
		rvExtra: []string{"--echo-ports", "0,0"}}
	w.rv = rv.rv
	cleanupRm(t, "container", rv.rv)
	must(t, 2*time.Minute, "", rv.apply(t, sh.cmd(t, gRvHost))...)
	var rvURL string
	w.waitFor("the rendezvous's HTTP address", time.Minute, func() string {
		r := run(time.Minute, "", "docker", "logs", rv.rv)
		m := regexp.MustCompile(`(?m)^http (\S+)$`).FindStringSubmatch(r.stdout)
		if m == nil {
			return "not printed yet"
		}
		rvURL = "http://" + m[1]
		return ""
	})

	src, _, _ := sourceTree(t)
	a := &box{name: name("a"), volume: name("a-data"), display: "Server A"}
	b := &box{name: name("b"), volume: name("b-data"), display: "Server B"}
	w.boxes = []*box{a, b}
	var subs []subst
	for _, bx := range w.boxes {
		addr := testnet.Addr(t)
		s := subst{image: boxImage, b: bx, src: src, restore: restoreFolder(t), rvURL: rvURL,
			env: []string{"BWF_UDP_PORT=0", "BWF_WEB=" + freeTCPAddr(t, addr)}}
		w.startBox(g, gRunHost, s)
		must(t, time.Minute, "", "docker", "exec", bx.name, "bwf", "settings", "--forwarder-bind", addr)
		subs = append(subs, s)
	}
	subs[0].friend, subs[1].friend = b.display, a.display
	invite := w.pair(g, subs[0], subs[1])
	w.backup(g, subs[0])
	w.checkLogs(invite)
	if l := w.logs(); strings.Contains(l, "address already in use") {
		t.Errorf("a listener met an address in use:\n%s", l)
	}
}

// freeTCPAddr is ip with a TCP port that is free on it now (the kernel's
// pick, released at once for the container to take).
func freeTCPAddr(t *testing.T, ip string) string {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// outboundAddr is the address this host sends from to the internet: the
// local side of a UDP socket "connected" to a documentation address (no
// packet is sent). The test fails on a host with no such address.
func outboundAddr(t *testing.T) string {
	t.Helper()
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		t.Fatalf("this host has no outbound IPv4 address for the host-network test: %v", err)
	}
	defer c.Close()
	ip := c.LocalAddr().(*net.UDPAddr).IP
	if ip.IsLoopback() || ip.IsUnspecified() {
		t.Fatalf("this host's outbound address is %v: the host-network test needs another", ip)
	}
	return ip.String()
}

// TestImageArbitraryUser: the image runs as another user whose /data is
// writable (contracts §27.8.1), and bwf answers as that user.
func TestImageArbitraryUser(t *testing.T) {
	t.Parallel()
	boxImage, _ := loadImages(t)
	netw := name("net")
	cleanupRm(t, "network", netw)
	must(t, time.Minute, "", "docker", "network", "create", "--internal", netw)
	c := name("user")
	cleanupRm(t, "container", c)
	// A tmpfs /data owned by the user. docker spells it as contracts
	// §27.15.3 does; podman's --tmpfs has no uid option, and its --mount
	// says "U=true" (owned by the container's user).
	mount := []string{"--tmpfs", "/data:rw,mode=0700,uid=12345,gid=12345"}
	if filepath.Base(engine) == "podman" {
		mount = []string{"--mount", "type=tmpfs,destination=/data,tmpfs-mode=0700,U=true"}
	}
	argv := []string{"docker", "run", "-d", "--name", c, "--network", netw,
		"-e", "BWF_RENDEZVOUS=http://127.0.0.1:9", "--user", "12345:12345"}
	argv = append(append(argv, mount...), boxImage)
	must(t, 2*time.Minute, "", argv...)
	w := &world{t: t, rv: c}
	w.waitFor("bwf status as uid 12345", 2*time.Minute, func() string {
		r := run(time.Minute, "", "docker", "exec", "--user", "12345:12345", c, "bwf", "status")
		if r.err != nil || !strings.Contains(r.stdout, "This server") {
			return fmt.Sprintf("%v %s %s", r.err, r.stdout, r.stderr)
		}
		return ""
	})
}

// TestImageRestoreDir: the server image has /data and /restore, empty
// directories of mode 0700 owned by the image's user 65532, and declares
// both as volumes (the guide mounts a host folder at /restore). The
// directories are read from the image archive the release made.
func TestImageRestoreDir(t *testing.T) {
	t.Parallel()
	boxImage, _ := loadImages(t)
	var vols map[string]any
	out := must(t, time.Minute, "", "docker", "image", "inspect", "--format", "{{json .Config.Volumes}}", boxImage)
	if err := json.Unmarshal([]byte(out), &vols); err != nil {
		t.Fatalf("image volumes %q: %v", out, err)
	}
	for _, v := range []string{"/data", "/restore"} {
		if _, ok := vols[v]; !ok {
			t.Errorf("the image does not declare the volume %s: %v", v, vols)
		}
	}
	files, _ := filepath.Glob(filepath.Join(images.dir, "bwf-[0-9]*-linux-"+hostArch()+".docker.tar"))
	if len(files) != 1 {
		t.Fatalf("server image archives: %v", files)
	}
	found := map[string]string{}
	forEachLayerEntry(t, files[0], func(h *tar.Header) {
		n := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		switch {
		case n == "data" || n == "restore":
			found[n] = fmt.Sprintf("%v %d:%d", h.FileInfo().Mode(), h.Uid, h.Gid)
		case strings.HasPrefix(n, "data/") || strings.HasPrefix(n, "restore/"):
			t.Errorf("the image's /%s is not empty", n)
		}
	})
	for _, d := range []string{"data", "restore"} {
		if want := "drwx------ 65532:65532"; found[d] != want {
			t.Errorf("/%s in the image: %q, want %q", d, found[d], want)
		}
	}
}

// forEachLayerEntry calls fn for every entry of every layer of a
// docker-archive file (each layer a tar file, maybe gzip-compressed).
func forEachLayerEntry(t *testing.T, archive string, fn func(*tar.Header)) {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var manifest []struct{ Layers []string }
	layers := map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "manifest.json" {
			if err := json.Unmarshal(b, &manifest); err != nil {
				t.Fatal(err)
			}
			continue
		}
		layers[h.Name] = b
	}
	if len(manifest) != 1 || len(manifest[0].Layers) == 0 {
		t.Fatalf("%s: unexpected manifest %+v", archive, manifest)
	}
	for _, l := range manifest[0].Layers {
		var r io.Reader = bytes.NewReader(layers[l])
		if zr, err := gzip.NewReader(bytes.NewReader(layers[l])); err == nil {
			r = zr
		}
		lr := tar.NewReader(r)
		for {
			h, err := lr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("layer %s: %v", l, err)
			}
			fn(h)
		}
	}
}
