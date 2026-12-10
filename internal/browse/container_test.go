package browse

import (
	"io"
	"io/fs"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestNotMounted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linux server or container (mount table, Unix paths); Windows places are tested on their own")
	}
	mi := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(mountinfo)), nil }
	env := PlaceEnv{GOOS: "linux", DataDir: "/data", MountInfo: mi, InContainer: true}
	// /mnt/tank is the writable mount; /srv/photos and /media/My Music are
	// read-only and /data is bwf's own.
	want := []string{"/mnt/tank"}
	for _, c := range []struct {
		path string
		not  bool
	}{
		{"/restore/x", true}, {"/home/me", true}, {"/tmp/r", true},
		{"/mnt/tank", false}, {"/mnt/tank/restore", false}, {"/media/My Music/r", false},
		{"/mnt/tankx", true}, {"/srv/photos/r", false},
	} {
		not, got := NotMounted(env, c.path)
		if not != c.not {
			t.Errorf("%s: not mounted = %v, want %v", c.path, not, c.not)
		}
		if not && !slices.Equal(got, want) {
			t.Errorf("%s: mounted folders %v, want %v", c.path, got, want)
		}
	}
	// Outside a container, or with no readable mounts, nothing is said.
	env.InContainer = false
	if not, _ := NotMounted(env, "/restore/x"); not {
		t.Error("not in a container")
	}
	env.InContainer, env.MountInfo = true, nil
	if not, _ := NotMounted(env, "/restore/x"); not {
		t.Error("no mount information")
	}
}

func TestInContainer(t *testing.T) {
	stat := func(have ...string) func(string) (fs.FileInfo, error) {
		return func(p string) (fs.FileInfo, error) {
			if slices.Contains(have, p) {
				return fakeFI{}, nil
			}
			return nil, fs.ErrNotExist
		}
	}
	read := func(text string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if text == "" {
				return nil, fs.ErrNotExist
			}
			return []byte(text), nil
		}
	}
	for _, c := range []struct {
		name   string
		stat   func(string) (fs.FileInfo, error)
		cgroup string
		want   bool
	}{
		{"docker file", stat("/.dockerenv"), "", true},
		{"podman file", stat("/run/.containerenv"), "", true},
		{"cgroup v1 docker", stat(), "12:cpu:/docker/0123abcd\n", true},
		{"cgroup v1 kubernetes", stat(), "1:name=systemd:/kubepods/burstable/pod1/abc\n", true},
		{"cgroup v2 docker scope", stat(), "0::/system.slice/docker-0123.scope\n", true},
		{"host cgroup v2", stat(), "0::/user.slice/user-1000.slice/session-2.scope\n", false},
		{"host cgroup v1", stat(), "12:cpu:/user.slice\n1:name=systemd:/init.scope\n", false},
		{"nothing", stat(), "", false},
	} {
		if got := InContainer(c.stat, read(c.cgroup)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
