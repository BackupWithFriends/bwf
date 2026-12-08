package localapi

import (
	"errors"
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

// ResolveSocket finds the local API socket the way every client does
// (contracts §11.4, §26.4): socketFlag, else BWF_SOCKET, else
// <dir>/bwfd.sock where dir is dataFlag, else BWF_DATA, else
// DefaultDataDir(). getenv reads the environment (os.Getenv, or a test's
// map). The path is returned as found: a relative one stays relative.
func ResolveSocket(socketFlag, dataFlag string, getenv func(string) string) (string, error) {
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
	if data == "" {
		d, err := DefaultDataDir()
		if err != nil {
			return "", err
		}
		data = d
	}
	return DefaultSocketPath(data), nil
}
