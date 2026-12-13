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
	// A host folder that is itself on tmpfs (a /tmp in RAM) bound at
	// /restore, as podman shows it, counts as mounted; the container's own
	// fresh tmpfs (root "/") and the runtime's files do not.
	tmpfsHost := strings.Join([]string{
		`2141 2921 0:52 /scratch/r /restore rw,nosuid,nodev - tmpfs tmpfs rw,inode64`,
		`2142 2921 0:52 /scratch/p /srv/photos ro,nosuid,nodev - tmpfs tmpfs rw,inode64`,
		`2143 2921 0:77 /containers/x/userdata/hosts /etc/hosts rw,nosuid,nodev - tmpfs tmpfs rw`,
		`2150 2921 0:80 / /scratchpad rw,nosuid,nodev - tmpfs tmpfs rw`,
		`2921 2164 0:263 / / rw,nodev,relatime - overlay overlay rw`,
	}, "\n") + "\n"
	tenv := PlaceEnv{GOOS: "linux", DataDir: "/data", InContainer: true,
		MountInfo: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(tmpfsHost)), nil }}
	if not, _ := NotMounted(tenv, "/restore/photos"); not {
		t.Error("a host folder on tmpfs bound at /restore: refused")
	}
	if not, got := NotMounted(tenv, "/scratchpad/r"); !not || !slices.Equal(got, []string{"/restore"}) {
		t.Errorf("the container's own tmpfs: not mounted %v, folders %v; want true, [/restore]", not, got)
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
