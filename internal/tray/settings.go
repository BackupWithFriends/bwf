package tray

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// The tray's settings file (contracts §28.6.4): the notification
// settings and what the tray has already told. It is the tray's own,
// outside bwfd's data directory, and nothing in it is secret.

// settingsVersion is the file's version; a file of another version is
// read as the defaults and never overwritten.
const settingsVersion = 1

// SettingsPath is <configDir>/bwf/tray-<the 16 hex of LockPath>.json.
func SettingsPath(configDir, socket string) string {
	sum := sha256.Sum256([]byte(socket))
	return filepath.Join(configDir, "bwf", "tray-"+hex.EncodeToString(sum[:])[:16]+".json")
}

// Settings is the content of the settings file.
type Settings struct {
	Notify NotifySettings
	// Memory is nil while the file has no "memory" object (no file, or a
	// file that only the flags wrote): the first device status is then a
	// baseline (§28.6.1).
	Memory *NotifyMemory
}

// DefaultSettings are the settings without a file.
func DefaultSettings() Settings { return Settings{Notify: DefaultNotifySettings()} }

// ErrSettingsUnusable is wrapped by the error of a settings file that
// does not parse or has another version: it is read as the defaults and
// not written to.
var ErrSettingsUnusable = errors.New("the tray's settings file cannot be used")

// settingsJSON is the file as written.
type settingsJSON struct {
	Version         int           `json:"version"`
	Notifications   bool          `json:"notifications"`
	NotifyAfterDays int           `json:"notify_after_days"`
	Memory          *NotifyMemory `json:"memory,omitempty"`
}

// encodeSettings is the file's content for s.
func encodeSettings(s Settings) []byte {
	var mem *NotifyMemory
	if s.Memory != nil {
		m := *s.Memory
		m.ActiveSince, m.OldNotifiedFor = storedTime(m.ActiveSince), storedTime(m.OldNotifiedFor)
		mem = &m
	}
	b, err := json.Marshal(settingsJSON{Version: settingsVersion, Notifications: s.Notify.On,
		NotifyAfterDays: s.Notify.AfterDays, Memory: mem})
	if err != nil {
		panic(err) // not reached: plain values
	}
	return append(b, '\n')
}

// decodeSettings reads a file's content. Unknown keys are ignored and a
// value out of range (or of the wrong type) means its default; a file
// that is not a JSON object, or has another version, is an error
// wrapping ErrSettingsUnusable.
func decodeSettings(b []byte) (Settings, error) {
	s := DefaultSettings()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil || raw == nil {
		if err == nil {
			err = errors.New("not a JSON object")
		}
		return s, fmt.Errorf("%w: %v", ErrSettingsUnusable, err)
	}
	var version int
	if v, ok := raw["version"]; !ok || json.Unmarshal(v, &version) != nil || version != settingsVersion {
		return s, fmt.Errorf("%w: version %s, not %d (a newer bwf-tray's?)", ErrSettingsUnusable, raw["version"], settingsVersion)
	}
	var on bool
	if v, ok := raw["notifications"]; ok && json.Unmarshal(v, &on) == nil {
		s.Notify.On = on
	}
	var days int
	if v, ok := raw["notify_after_days"]; ok && json.Unmarshal(v, &days) == nil &&
		days >= MinNotifyAfterDays && days <= MaxNotifyAfterDays {
		s.Notify.AfterDays = days
	}
	var mem NotifyMemory
	if v, ok := raw["memory"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) && json.Unmarshal(v, &mem) == nil {
		mem.ActiveSince, mem.OldNotifiedFor = storedTime(mem.ActiveSince), storedTime(mem.OldNotifiedFor)
		s.Memory = &mem
	}
	return s, nil
}

// ReadSettings reads the settings file at path. A missing file is the
// defaults and no error; an unusable one is the defaults and an error
// wrapping ErrSettingsUnusable.
func ReadSettings(path string) (Settings, error) {
	s, _, err := readSettings(path)
	return s, err
}

// readSettings is ReadSettings that also returns the content read (nil
// for no file).
func readSettings(path string) (Settings, []byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultSettings(), nil, nil
	}
	if err != nil {
		return DefaultSettings(), nil, err
	}
	s, err := decodeSettings(b)
	return s, b, err
}

// writeFileAtomic writes b to path through a temporary file in the same
// directory and a rename (directory 0700, file 0600).
func writeFileAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tray-settings-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// UpdateSettings changes the notification settings in the file at path
// and keeps its memory (bwf-tray --notifications, --notify-after-days).
// An unusable file is not overwritten: the error wraps
// ErrSettingsUnusable.
func UpdateSettings(path string, change func(*NotifySettings)) error {
	s, old, err := readSettings(path)
	if err != nil {
		return err
	}
	change(&s.Notify)
	b := encodeSettings(s)
	if bytes.Equal(b, old) {
		return nil
	}
	return writeFileAtomic(path, b)
}

// fileStamp is what the tray compares to see that the file changed.
type fileStamp struct {
	exists bool
	size   int64
	mtime  time.Time
}

func stampOf(path string) fileStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{exists: true, size: fi.Size(), mtime: fi.ModTime()}
}

func (a fileStamp) same(b fileStamp) bool {
	return a.exists == b.exists && a.size == b.size && a.mtime.Equal(b.mtime)
}

// settingsStore is the App's view of the file. It belongs to the loop's
// goroutine. With no path it keeps the settings in memory only.
type settingsStore struct {
	path    string
	log     *slog.Logger
	cur     Settings
	content []byte    // the content last read or written; nil for none
	stamp   fileStamp // the file's, at the last read or write
	// unusable: the file does not parse or has another version, so it
	// is not written to (a newer tray's file is not overwritten).
	unusable error
}

func newSettingsStore(path string, log *slog.Logger) *settingsStore {
	return &settingsStore{path: path, log: log, cur: DefaultSettings()}
}

// load reads the file; an unusable one gives the defaults and one Warn
// line.
func (s *settingsStore) load() {
	if s.path == "" {
		return
	}
	st, b, err := readSettings(s.path)
	s.stamp, s.content, s.cur, s.unusable = stampOf(s.path), b, st, nil
	if err != nil {
		s.unusable = err
		s.content = nil
		s.log.Warn("tray: cannot use the settings file; using the defaults and leaving it as it is", "path", s.path, "err", err)
	}
}

// reload reads the file again when its size or modification time changed
// since the last read or write (the flags of §28.6.4 while a tray runs).
// It takes the settings from it and keeps the tray's own memory, if any.
func (s *settingsStore) reload() {
	if s.path == "" || stampOf(s.path).same(s.stamp) {
		return
	}
	mem := s.cur.Memory
	s.load()
	if mem != nil {
		s.cur.Memory = mem
	}
}

// write saves next when its content differs from the last read or
// written; on success it becomes the current settings.
func (s *settingsStore) write(next Settings) error {
	if s.unusable != nil {
		return fmt.Errorf("%s is left as it is (%v); remove it to start again", s.path, s.unusable)
	}
	b := encodeSettings(next)
	if s.path == "" || bytes.Equal(b, s.content) {
		s.cur, s.content = next, b
		return nil
	}
	if err := writeFileAtomic(s.path, b); err != nil {
		return err
	}
	s.cur, s.content, s.stamp = next, b, stampOf(s.path)
	return nil
}

// setNotify changes the settings (the menu's checkbox); on failure they
// stay as they were.
func (s *settingsStore) setNotify(n NotifySettings) error {
	next := s.cur
	next.Notify = n
	return s.write(next)
}

// setMemory keeps the new memory, and saves it when it changed. A failed
// write is logged and tried again at the next change; an unusable file is
// not written to (already logged by load).
func (s *settingsStore) setMemory(m NotifyMemory) {
	if s.cur.Memory != nil && s.cur.Memory.Equal(m) {
		return
	}
	next := s.cur
	next.Memory = &m
	if s.unusable != nil {
		s.cur = next
		return
	}
	if err := s.write(next); err != nil {
		s.cur.Memory = &m
		s.log.Warn("tray: cannot save the settings file", "path", s.path, "err", err)
	}
}
