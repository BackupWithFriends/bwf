package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
	"github.com/backupwithfriends/bwf/internal/tray"
)

// autostartBackend ticks "Start at login" on the first model and
// chooses "Quit tray" once a model shows it ticked.
type autostartBackend struct {
	mu      sync.Mutex
	clicked bool
	clicks  chan tray.ItemID
	quit    chan struct{}
	once    sync.Once
}

func (b *autostartBackend) Run(ready func()) { go ready(); <-b.quit }
func (b *autostartBackend) Apply(m tray.Model) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case !b.clicked:
		b.clicked = true
		go func() { b.clicks <- tray.ItemAutostart }()
	case m.Items[tray.ItemAutostart].Checked:
		go func() { b.clicks <- tray.ItemQuit }()
	}
}
func (b *autostartBackend) Clicks() <-chan tray.ItemID { return b.clicks }
func (b *autostartBackend) Quit()                      { b.once.Do(func() { close(b.quit) }) }

// TestRunAutostartFromEnv: a tray that found its socket through
// BWF_DATA or BWF_SOCKET writes a start-at-login entry that names that
// socket, since the login session has no BWF_* variables; with the
// default socket the entry has no --socket.
func TestRunAutostartFromEnv(t *testing.T) {
	// BWF_SOCKET names a fake daemon; BWF_DATA and the default name a
	// socket nobody listens on (the tray then shows bwfd as down, and
	// "Start at login" still works).
	api := localapitest.New(t)
	st := localapi.Status{Role: "device", Device: &localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: "none"}}}
	api.Set("GET /v1/status", 200, st)
	dataDir := t.TempDir()
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string // the Exec line
	}{
		{"--data and --log-file", nil, []string{"--data", dataDir, "--log-file", filepath.Join(dataDir, "tray.log")},
			`Exec="/opt/bwf/bwf-tray" "--socket" "` + filepath.Join(dataDir, "bwfd.sock") + `" "--log-file" "` + filepath.Join(dataDir, "tray.log") + `"`},
		{"BWF_DATA", map[string]string{"BWF_DATA": dataDir}, nil,
			`Exec="/opt/bwf/bwf-tray" "--socket" "` + filepath.Join(dataDir, "bwfd.sock") + `"`},
		{"BWF_SOCKET", map[string]string{"BWF_SOCKET": api.Socket}, nil,
			`Exec="/opt/bwf/bwf-tray" "--socket" "` + api.Socket + `"`},
		{"default", nil, nil, `Exec="/opt/bwf/bwf-tray"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", cfg)
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			be := &autostartBackend{clicks: make(chan tray.ItemID), quit: make(chan struct{})}
			sys, _, errb := testSystem(t, tc.env, be)
			done := make(chan int)
			go func() { done <- run(tc.args, sys) }()
			select {
			case code := <-done:
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errb)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("bwf-tray did not quit")
			}
			b, err := os.ReadFile(filepath.Join(cfg, "autostart", "bwf-tray.desktop"))
			if err != nil {
				t.Fatalf("no entry: %v\n%s", err, errb)
			}
			var exec string
			for _, l := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(l, "Exec=") {
					exec = l
				}
			}
			if exec != tc.want {
				t.Errorf("entry %q, want %q", exec, tc.want)
			}
		})
	}
}
