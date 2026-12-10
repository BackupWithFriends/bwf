package main

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// TestServiceFlag: the --service rules of contracts §35.2.1 on each
// system, with the system and the service manager's answer given.
func TestServiceFlag(t *testing.T) {
	sysData := filepath.Join("/system", "bwf")
	sysSock := filepath.Join("/system", "run", "bwfd.sock")
	mk := func(goos string, isSvc bool, err error) host {
		return host{
			goos:          goos,
			isService:     func() (bool, error) { return isSvc, err },
			systemDataDir: func() (string, error) { return sysData, nil },
			systemSocket:  func() string { return sysSock },
		}
	}
	for _, tc := range []struct {
		name    string
		h       host
		wantErr string
	}{
		{"linux", mk("linux", false, nil), "--service is for Windows and macOS; on Linux use the bwfd.service unit"},
		{"freebsd", mk("freebsd", false, nil), "--service is for Windows and macOS; on Linux use the bwfd.service unit"},
		{"windows, not from the service manager", mk("windows", false, nil), "--service is started by the service manager; use: sc start bwfd"},
		{"windows, cannot tell", mk("windows", false, errors.New("boom")), "--service: cannot tell whether the service manager started bwfd: boom"},
		{"windows, service manager", mk("windows", true, nil), ""},
		{"darwin", mk("darwin", false, nil), ""},
	} {
		cfg, _, err := parseConfigOn(tc.h, []string{"--service"}, env(nil), io.Discard)
		if tc.wantErr != "" {
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("%s: err = %v, want %q", tc.name, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !cfg.SystemInstall || cfg.DataDir != sysData || cfg.SocketPath != sysSock {
			t.Errorf("%s: system %v, data %q, socket %q", tc.name, cfg.SystemInstall, cfg.DataDir, cfg.SocketPath)
		}
	}

	// A flag or its variable still names the data directory and socket.
	h := mk("darwin", false, nil)
	cfg, _, err := parseConfigOn(h, []string{"--service", "--data", "/d", "--socket", "/s.sock"}, env(nil), io.Discard)
	if err != nil || cfg.DataDir != "/d" || cfg.SocketPath != "/s.sock" || !cfg.SystemInstall {
		t.Errorf("flags: %+v, %v", cfg, err)
	}
	cfg, _, err = parseConfigOn(h, []string{"--service"}, env(map[string]string{"BWF_DATA": "/e", "BWF_SOCKET": "/e.sock"}), io.Discard)
	if err != nil || cfg.DataDir != "/e" || cfg.SocketPath != "/e.sock" {
		t.Errorf("variables: %+v, %v", cfg, err)
	}
	// The system socket also when only the data directory is given.
	cfg, _, err = parseConfigOn(h, []string{"--service", "--data", "/d"}, env(nil), io.Discard)
	if err != nil || cfg.SocketPath != sysSock {
		t.Errorf("--data only: socket %q, %v", cfg.SocketPath, err)
	}
	// No socket group in a system install.
	_, _, err = parseConfigOn(h, []string{"--service", "--socket-group", "0"}, env(nil), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--socket-group is not used with --service") {
		t.Errorf("--socket-group: %v", err)
	}
	// Without --service nothing changes: the per-user directory.
	cfg, _, err = parseConfigOn(h, nil, env(map[string]string{"XDG_DATA_HOME": "/xdg"}), io.Discard)
	if err != nil || cfg.SystemInstall || cfg.DataDir == sysData || cfg.SocketPath != "" {
		t.Errorf("without --service: %+v, %v", cfg, err)
	}
}

// TestServiceFlagExit: on Linux, --service is a usage error (exit 2)
// with the contract's message.
func TestServiceFlagExit(t *testing.T) {
	if thisHost.goos != "linux" {
		t.Skip("the Linux rule")
	}
	var out strings.Builder
	if code := run([]string{"--service"}, env(nil), &out); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if want := "bwfd: --service is for Windows and macOS; on Linux use the bwfd.service unit\n"; out.String() != want {
		t.Errorf("stderr %q, want %q", out.String(), want)
	}
}
