package browse

import (
	"bufio"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Place is a folder the picker offers as a starting point.
type Place struct {
	Path  string
	Label string
}

// PlaceEnv is the outside world of Places, replaced in tests.
type PlaceEnv struct {
	GOOS    string
	Device  bool   // a client: the person's own folders and the disks
	Home    string // the account's home folder (clients)
	DataDir string // bwf's data folder: never a place, nor anything inside it
	// Known returns a client's Documents, Pictures and Desktop folders
	// (folders.Env.Known); nil or an error: none.
	Known func(id string) (string, error)
	Stat  func(string) (fs.FileInfo, error)
	Glob  func(string) ([]string, error)
	// MountInfo opens /proc/self/mountinfo (Linux); nil or an error: none.
	MountInfo func() (io.ReadCloser, error)
	// InContainer: bwfd runs in a container (Docker, Podman).
	InContainer bool
	// SystemInstall: bwfd is a Windows service or a macOS LaunchDaemon
	// (contracts §35.7): a client's places are every account's folders
	// (the folder that holds them) and the disks, not the service
	// account's own.
	SystemInstall bool
}

// RealPlaceEnv is this process's world.
func RealPlaceEnv(dataDir string, device, system bool, known func(string) (string, error)) PlaceEnv {
	home, _ := os.UserHomeDir()
	e := PlaceEnv{GOOS: runtime.GOOS, Device: device, Home: home, DataDir: dataDir, Known: known,
		Stat: os.Stat, Glob: filepath.Glob, SystemInstall: system}
	if runtime.GOOS == "linux" {
		e.MountInfo = func() (io.ReadCloser, error) { return os.Open("/proc/self/mountinfo") }
		e.InContainer = realInContainer()
	}
	return e
}

// Places lists the likely places of data that exist, in order: on a
// client the home folder, its Documents, Pictures and Desktop, and the
// disk roots; on a server Synology volumes (/volume*), Unraid's shares
// (/mnt/user), TrueNAS pools (/mnt/POOL, mounted ZFS), /srv, /home and
// /data, and in a container the folders mounted into it. bwf's data
// folder, anything inside it and system folders are never places.
func Places(env PlaceEnv) []Place {
	goos := env.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	stat := env.Stat
	if stat == nil {
		stat = os.Stat
	}
	glob := env.Glob
	if glob == nil {
		glob = filepath.Glob
	}
	dd := Rules{DataDir: env.DataDir}.realDataDir()
	var out []Place
	add := func(p, label string) {
		if p == "" || !filepath.IsAbs(p) && goos != "windows" {
			return
		}
		if fi, err := stat(p); err != nil || !fi.IsDir() {
			return
		}
		real := p
		if r, err := filepath.EvalSymlinks(p); err == nil {
			real = r
		}
		if Inside(real, dd) || Inside(p, dd) || IsSystem(goos, real) {
			return
		}
		if slices.ContainsFunc(out, func(q Place) bool { return q.Path == p }) {
			return
		}
		out = append(out, Place{Path: p, Label: label})
	}
	usersRoot := func() string {
		if goos == "windows" {
			return `C:\Users`
		}
		return "/Users"
	}
	disks := func() {
		if goos == "windows" {
			for c := 'C'; c <= 'Z'; c++ {
				add(string(c)+`:\`, "Disk "+string(c)+":")
			}
			return
		}
		// macOS: each volume, not the system volume's own entry (a link
		// to /).
		vols, _ := glob("/Volumes/*")
		sort.Strings(vols)
		for _, v := range vols {
			if r, err := filepath.EvalSymlinks(v); err == nil && r == "/" {
				continue
			}
			add(v, "Volume "+filepath.Base(v))
		}
	}
	if (goos == "windows" || goos == "darwin") && (!env.Device || env.SystemInstall) {
		// A Windows or macOS server, or a system install's client
		// (contracts §35.7): every account's folders and the disks.
		add(usersRoot(), "Every account's folders")
		disks()
		return out
	}
	if env.Device {
		add(env.Home, "Home folder")
		for _, k := range []struct{ id, label string }{{"Documents", "Documents"}, {"Pictures", "Pictures"}, {"Desktop", "Desktop"}} {
			p := ""
			if env.Known != nil {
				if v, err := env.Known(k.id); err == nil {
					p = v
				}
			}
			if p == "" && env.Home != "" {
				p = joinFor(goos, env.Home, k.id)
			}
			add(p, k.label)
		}
		if goos == "windows" {
			for c := 'C'; c <= 'Z'; c++ {
				add(string(c)+`:\`, "Disk "+string(c)+":")
			}
		} else {
			add("/", "This computer's disk")
		}
		return out
	}
	mounts := readMounts(env)
	if vols, err := glob("/volume[0-9]*"); err == nil {
		sort.Strings(vols)
		for _, v := range vols {
			add(v, "Synology "+strings.TrimPrefix(v, "/"))
		}
	}
	add("/mnt/user", "Unraid shares")
	for _, m := range mounts {
		// TrueNAS mounts each pool at /mnt/POOL, as ZFS.
		if m.fstype == "zfs" && filepath.Dir(m.point) == "/mnt" && !strings.HasPrefix(filepath.Base(m.point), ".") {
			add(m.point, "TrueNAS pool "+filepath.Base(m.point))
		}
	}
	add("/srv", "Server data (/srv)")
	add("/home", "Home folders (/home)")
	add("/data", "Data (/data)")
	if env.InContainer {
		for _, m := range mounts {
			if m.bind {
				add(m.point, "Mounted into this container")
			}
		}
	}
	return out
}

func joinFor(goos string, elem ...string) string {
	if goos == "windows" {
		return strings.Join(elem, `\`)
	}
	return filepath.Join(elem...)
}

// mount is one line of /proc/self/mountinfo.
type mount struct {
	point  string
	fstype string
	bind   bool // a folder from outside: a bind mount or a volume
	ro     bool // mounted read-only
}

// virtualFS are the file systems that hold no one's data.
var virtualFS = map[string]bool{
	"proc": true, "sysfs": true, "tmpfs": true, "devtmpfs": true, "devpts": true, "mqueue": true,
	"cgroup": true, "cgroup2": true, "overlay": true, "shm": true, "securityfs": true, "debugfs": true,
	"tracefs": true, "pstore": true, "bpf": true, "hugetlbfs": true, "autofs": true, "configfs": true,
	"fusectl": true, "binfmt_misc": true, "nsfs": true, "ramfs": true, "rpc_pipefs": true, "efivarfs": true,
	"selinuxfs": true, "fuse.lxcfs": true, "squashfs": true,
}

// skipMountPoints are a container's own mounts that are never data: the
// files Docker and Podman put into it, and system folders.
func skipMountPoint(p string) bool {
	if p == "/" {
		return true
	}
	for _, s := range []string{"/proc", "/sys", "/dev", "/run", "/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/tmp", "/var/run", "/var/lib/docker", "/var/lib/containers"} {
		if Inside(p, s) {
			return true
		}
	}
	return false
}

// readMounts parses /proc/self/mountinfo (see proc(5)): field 5 is the
// mount point, the field after " - " the file system type.
func readMounts(env PlaceEnv) []mount {
	if env.MountInfo == nil {
		return nil
	}
	rc, err := env.MountInfo()
	if err != nil {
		return nil
	}
	defer rc.Close()
	return parseMountInfo(rc)
}

func parseMountInfo(r io.Reader) []mount {
	var out []mount
	sc := bufio.NewScanner(io.LimitReader(r, 4<<20))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		sep := slices.Index(f, "-")
		if len(f) < 7 || sep < 6 || sep+1 >= len(f) {
			continue
		}
		root, point, fstype := unescapeMount(f[3]), unescapeMount(f[4]), f[sep+1]
		m := mount{point: point, fstype: fstype, ro: slices.Contains(strings.Split(f[5], ","), "ro")}
		// A folder of the host bound into a container keeps the host's
		// file system type, tmpfs too when the host's folder is on one
		// (a /tmp in RAM): its root (field 4) is then that folder, where
		// a container's own fresh tmpfs has the root "/".
		hostTmpfs := fstype == "tmpfs" && root != "/"
		m.bind = (!virtualFS[fstype] || hostTmpfs) && !strings.HasPrefix(fstype, "fuse.snap") && !skipMountPoint(point)
		out = append(out, m)
	}
	return out
}

// unescapeMount undoes the octal escapes of mountinfo (\040 is a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
