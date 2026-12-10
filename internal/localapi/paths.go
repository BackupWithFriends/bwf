package localapi

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// SocketName is the local API socket's file name in the data directory.
const SocketName = "bwfd.sock"

// MaxSocketPath is the longest socket path bwfd accepts, in bytes. The
// kernel limit is 108 on Linux and 104 on macOS, including the final NUL;
// 99 leaves a margin on both.
const MaxSocketPath = 99

// DefaultDataDir returns the default data directory (contracts §11.1):
//
//   - Linux and other Unix: $XDG_DATA_HOME/bwf, or ~/.local/share/bwf;
//   - macOS: ~/Library/Application Support/bwf;
//   - Windows: %LocalAppData%\bwf.
//
// The Docker image sets BWF_DATA=/data instead.
func DefaultDataDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LocalAppData"); d != "" {
			return filepath.Join(d, "bwf"), nil
		}
		return "", errors.New("cannot find the data directory: LocalAppData is not set; use --data")
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot find the home directory; use --data")
		}
		return filepath.Join(home, "Library", "Application Support", "bwf"), nil
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" && filepath.IsAbs(d) {
			return filepath.Join(d, "bwf"), nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot find the home directory; use --data")
		}
		return filepath.Join(home, ".local", "share", "bwf"), nil
	}
}

// DefaultSocketPath returns the socket path for a data directory.
func DefaultSocketPath(dataDir string) string {
	return filepath.Join(dataDir, SocketName)
}

// SystemSocketPath is the box service's socket on Linux (contracts
// §27.4.2): the packages' bwfd.service listens here, mode 0660, group bwf.
const SystemSocketPath = "/run/bwf/bwfd.sock"

// macOS system install paths (contracts §35.1).
const (
	darwinSystemDataDir = "/Library/Application Support/bwf"
	darwinSystemSocket  = "/var/run/bwf/bwfd.sock"
)

// SystemDataDir is the data directory of a system install (bwfd
// --service, contracts §35.1): %ProgramData%\bwf on Windows,
// /Library/Application Support/bwf on macOS. Other systems have none
// (Linux runs the packages' bwfd.service with its own --data).
func SystemDataDir() (string, error) {
	return systemDataDir(runtime.GOOS, os.Getenv)
}

// systemDataDir is SystemDataDir for a given system and environment.
func systemDataDir(goos string, getenv func(string) string) (string, error) {
	switch goos {
	case "windows":
		if d := getenv("ProgramData"); d != "" {
			return filepath.Join(d, "bwf"), nil
		}
		return "", errors.New("cannot find the system data directory: ProgramData is not set; use --data")
	case "darwin":
		return darwinSystemDataDir, nil
	}
	return "", errors.New("there is no system install on " + goos)
}

// SystemSocket is the system service's socket (contracts §27.4.2,
// §35.9): SystemSocketPath on Linux, %ProgramData%\bwf\bwfd.sock on
// Windows, /var/run/bwf/bwfd.sock on macOS; "" elsewhere (and on Windows
// without ProgramData).
func SystemSocket() string {
	return systemSocket(runtime.GOOS, os.Getenv)
}

// systemSocket is SystemSocket for a given system and environment.
func systemSocket(goos string, getenv func(string) string) string {
	switch goos {
	case "linux":
		return SystemSocketPath
	case "windows":
		d, err := systemDataDir(goos, getenv)
		if err != nil {
			return ""
		}
		return DefaultSocketPath(d)
	case "darwin":
		return darwinSystemSocket
	}
	return ""
}

// ResolveSocket finds the local API socket the way every client does
// (contracts §11.4, §26.4, §27.4.2, §35.9): socketFlag, else BWF_SOCKET,
// else <dir>/bwfd.sock where dir is dataFlag, else BWF_DATA. With none
// of those given: the per-user default <DefaultDataDir()>/bwfd.sock if a
// file exists there; else SystemSocket() if a file exists there; else
// the per-user default (so that error messages name it). getenv reads
// the environment (os.Getenv, or a test's map). The path is returned as
// found: a relative one stays relative.
func ResolveSocket(socketFlag, dataFlag string, getenv func(string) string) (string, error) {
	return resolveSocket(socketFlag, dataFlag, getenv, DefaultDataDir, SystemSocket())
}

// resolveSocket is ResolveSocket with the default data directory and the
// system socket ("" for none) given, for tests.
func resolveSocket(socketFlag, dataFlag string, getenv func(string) string,
	defaultDataDir func() (string, error), system string) (string, error) {
	if socketFlag != "" {
		return socketFlag, nil
	}
	if s := getenv("BWF_SOCKET"); s != "" {
		return s, nil
	}
	data := dataFlag
	if data == "" {
		data = getenv("BWF_DATA")
	}
	if data != "" {
		return DefaultSocketPath(data), nil
	}
	d, err := defaultDataDir()
	if err == nil {
		perUser := DefaultSocketPath(d)
		if exists(perUser) || system == "" || !exists(system) {
			return perUser, nil
		}
		return system, nil
	}
	// No home directory: the system socket if there is one.
	if system != "" && exists(system) {
		return system, nil
	}
	return "", err
}

// exists reports whether something is at path. A permission error
// counts as present: a caller outside the box's group cannot even look
// into /run/bwf, and should be told about the group (Client), not that
// no bwfd runs.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil || errors.Is(err, fs.ErrPermission)
}
