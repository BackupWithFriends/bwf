package daemon

import (
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// shortSocketDir is a directory with a short path for test sockets (the
// kernel limits socket paths to about 100 bytes). On macOS it is under
// /tmp: $TMPDIR there (/var/folders/...) is already about 50 bytes.
func shortSocketDir(t testing.TB) string {
	t.Helper()
	base := ""
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// watchModes Lstats path in a loop until stop is closed and returns every
// mode it saw (the final socket name must never exist with another mode).
func watchModes(path string, stop <-chan struct{}) func() []fs.FileMode {
	var mu sync.Mutex
	var seen []fs.FileMode
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if fi, err := os.Lstat(path); err == nil {
				mu.Lock()
				if !slices.Contains(seen, fi.Mode()) {
					seen = append(seen, fi.Mode())
				}
				mu.Unlock()
			}
		}
	}()
	return func() []fs.FileMode {
		<-done
		mu.Lock()
		defer mu.Unlock()
		return seen
	}
}

// TestListenSocketModes: without a group the socket is 0600; with a
// group the test process belongs to (its primary group) it is 0660 with
// that group; in both cases the final name is never seen with another
// mode, and the private directory it was made in is gone (contracts
// §27.4.1).
func TestListenSocketModes(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no file modes on Windows sockets")
	}
	for _, c := range []struct {
		name  string
		group *SocketGroup
		mode  fs.FileMode
	}{
		{"no group", nil, 0o600},
		{"own group", &SocketGroup{Name: "test", GID: os.Getgid()}, 0o660},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := shortSocketDir(t)
			// A lax directory and umask must not matter.
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "bwfd.sock")
			stop := make(chan struct{})
			seen := watchModes(path, stop)
			ln, err := listenSocket(path, c.group)
			// Let the watcher see the final file a few times.
			time.Sleep(20 * time.Millisecond)
			close(stop)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			fi, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != c.mode {
				t.Errorf("mode %v, want socket %#o", fi.Mode(), c.mode)
			}
			if c.group != nil {
				if gid, ok := fileGID(fi); !ok || gid != c.group.GID {
					t.Errorf("group %d, want %d", gid, c.group.GID)
				}
			}
			for _, m := range seen() {
				if m.Perm() != c.mode {
					t.Errorf("the socket's final name was seen with mode %v", m)
				}
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 1 || entries[0].Name() != "bwfd.sock" {
				t.Errorf("directory holds %v, want only bwfd.sock", entries)
			}
			// It answers.
			go func() {
				if c, err := ln.Accept(); err == nil {
					c.Close()
				}
			}()
			conn, err := net.Dial("unix", path)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			conn.Close()
		})
	}
}

// TestListenSocketGroupFailure: a group the process may not give the
// socket to fails the start with the contract's message, and leaves
// neither the final name nor any temporary file or directory.
func TestListenSocketGroupFailure(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no socket group on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root may give a file to any group")
	}
	groups, _ := os.Getgroups()
	foreign := -1
	candidates := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 65534}
	if runtime.GOOS == "darwin" {
		// macOS decides membership through Directory Services, which
		// knows more groups than getgroups lists (an administrator may
		// give files to wheel): a group id no group has.
		candidates = []int{4194301}
	}
	for _, g := range candidates {
		if g != os.Getgid() && !slices.Contains(groups, g) {
			foreign = g
			break
		}
	}
	if foreign < 0 {
		t.Skip("no group outside the test process's groups found")
	}
	dir := shortSocketDir(t)
	path := filepath.Join(dir, "bwfd.sock")
	ln, err := listenSocket(path, &SocketGroup{Name: "other", GID: foreign})
	if err == nil {
		ln.Close()
		t.Fatal("listenSocket gave the socket to a foreign group")
	}
	if !strings.Contains(err.Error(), "cannot give the socket to group other: ") ||
		!strings.Contains(err.Error(), "is bwfd a member of that group?") {
		t.Errorf("err = %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

// TestSocketTemporaryNameLength: checkSocket counts the temporary name
// against the limit, so a path that fits but whose temporary name would
// not is refused before anything starts.
func TestSocketTemporaryNameLength(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no temporary socket name on Windows")
	}
	// A final path well under the limit whose directory is too long for
	// the temporary name.
	dir := "/tmp/" + strings.Repeat("d", 99-len("/tmp/")-len("/s")-4)
	path := dir + "/s"
	if len(path) > 99 || tempSocketPathLen(path) <= 99 {
		t.Fatalf("test path sizes wrong: %d %d", len(path), tempSocketPathLen(path))
	}
	if err := checkSocket(path); err == nil || !strings.Contains(err.Error(), "Use --socket to choose a shorter path") {
		t.Fatalf("checkSocket = %v", err)
	}
}

// TestSocketLongestDefaultName: a socket path of exactly the limit with
// the default name bwfd.sock (accepted before the temporary name
// existed) is still accepted, and listenSocket makes it, with and without
// a group: the temporary path is never longer than DIR/bwfd.sock.
func TestSocketLongestDefaultName(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix socket path limits")
	}
	base := shortSocketDir(t)
	pad := localapi.MaxSocketPath - len(base) - len("/") - len("/bwfd.sock")
	if pad < 1 {
		t.Skipf("temporary directory %s is too long for the test", base)
	}
	dir := filepath.Join(base, strings.Repeat("d", pad))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bwfd.sock")
	if len(path) != localapi.MaxSocketPath {
		t.Fatalf("test path is %d bytes, want %d", len(path), localapi.MaxSocketPath)
	}
	if n := tempSocketPathLen(path); n > len(path) {
		t.Errorf("temporary path %d bytes, longer than the final %d", n, len(path))
	}
	for _, g := range []*SocketGroup{nil, {Name: "own", GID: os.Getgid()}} {
		if err := checkSocket(path); err != nil {
			t.Fatalf("checkSocket(%d bytes) = %v", len(path), err)
		}
		ln, err := listenSocket(path, g)
		if err != nil {
			t.Fatalf("listenSocket(group %v) = %v", g, err)
		}
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Errorf("dial: %v", err)
		} else {
			c.Close()
		}
		ln.Close()
		os.Remove(path)
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("left behind: %v", entries)
		}
	}
}

// TestDaemonSocketGroup: a daemon started with a socket group makes its
// socket 0660 with that group, logs it at start, and removes the socket
// at shutdown; without, 0600 and its own log line (contracts §27.4.1).
func TestDaemonSocketGroup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no file modes on Windows sockets")
	}
	w := newTestWorld(t)
	for _, c := range []struct {
		name  string
		group *SocketGroup
		mode  fs.FileMode
		log   string
	}{
		{"group", &SocketGroup{Name: "testers", GID: os.Getgid()}, 0o660, "(mode 0660, group testers)"},
		{"none", nil, 0o600, "(mode 0600)"},
	} {
		var logs syncBuffer
		b := w.newBox("Box", func(cfg *Config) {
			cfg.SocketGroup = c.group
			cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		})
		fi, err := os.Lstat(b.cfg.SocketPath)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != c.mode {
			t.Errorf("%s: mode %v, want %#o", c.name, fi.Mode(), c.mode)
		}
		if want := "local API socket " + b.cfg.SocketPath + " " + c.log; !strings.Contains(logs.String(), want) {
			t.Errorf("%s: no log line %q in\n%s", c.name, want, logs.String())
		}
		b.stop()
		if _, err := os.Lstat(b.cfg.SocketPath); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the socket is still there after shutdown: %v", c.name, err)
		}
		if entries, _ := os.ReadDir(filepath.Dir(b.cfg.SocketPath)); len(entries) != 0 {
			t.Errorf("%s: left behind in the socket's directory: %v", c.name, entries)
		}
	}
}
