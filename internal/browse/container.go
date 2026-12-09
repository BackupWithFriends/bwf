package browse

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// InContainer reports whether this process runs in a container (Docker,
// Podman, Kubernetes, LXC): the marker files /.dockerenv and
// /run/.containerenv, else a container's name in the cgroup of process 1
// or of this process (cgroup v1 shows it; with cgroup v2 the marker files
// are what is left). stat and readFile are os.Stat and os.ReadFile in
// production.
func InContainer(stat func(string) (fs.FileInfo, error), readFile func(string) ([]byte, error)) bool {
	for _, f := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := stat(f); err == nil {
			return true
		}
	}
	for _, f := range []string{"/proc/1/cgroup", "/proc/self/cgroup"} {
		if b, err := readFile(f); err == nil && cgroupInContainer(string(b)) {
			return true
		}
	}
	return false
}

// cgroupInContainer reads the text of a /proc/PID/cgroup file.
func cgroupInContainer(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		// hierarchy-ID:controllers:path; only the path says anything.
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		for _, w := range []string{"/docker/", "/docker-", "/kubepods", "/libpod-", "/lxc/", "/containerd/", "/crio-", "/machine.slice/libpod"} {
			if strings.Contains(parts[2], w) {
				return true
			}
		}
	}
	return false
}

func realInContainer() bool { return InContainer(os.Stat, os.ReadFile) }

// NotMounted answers, for a path a program is about to write files into,
// whether bwfd runs in a container (env.InContainer) and the path is not
// on a folder mounted into it (a bind mount or a volume): the files would
// be inside the container and be lost when it is recreated. mounted lists
// the mounted folders, excluding bwf's data folder and anything inside
// it. When the mounts cannot be read, nothing can be said and the answer
// is false. path should be fully resolved (symlinks).
func NotMounted(env PlaceEnv, path string) (notMounted bool, mounted []string) {
	if !env.InContainer {
		return false, nil
	}
	mounts := readMounts(env)
	if len(mounts) == 0 {
		return false, nil
	}
	dd := Rules{DataDir: env.DataDir}.realDataDir()
	for _, m := range mounts {
		if !m.bind {
			continue
		}
		if Inside(path, m.point) {
			return false, nil
		}
		if m.ro || dd != "" && Inside(m.point, dd) {
			continue // not a place to restore into
		}
		mounted = append(mounted, filepath.Clean(m.point))
	}
	return true, mounted
}
