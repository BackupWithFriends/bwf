package bwfdlog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bwfd.log")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLastFatal(t *testing.T) {
	const fatal = "bwfd: this data directory belongs to a server.\n  bwfd was started as a client.\n  Rename the folder.\n"
	const log1 = "time=x level=INFO msg=\"bwfd starts\"\n"

	// The indented lines are kept, trimmed; the last of two failures wins.
	p := write(t, log1+"bwfd: first failure\n"+log1+fatal)
	first, rest, err := LastFatal(p, 0)
	if err != nil || first != "this data directory belongs to a server." ||
		!reflect.DeepEqual(rest, []string{"bwfd was started as a client.", "Rename the folder."}) {
		t.Fatalf("%q %q %v", first, rest, err)
	}

	// A failure followed by other lines is not returned (bwfd ran again).
	p = write(t, fatal+log1)
	if first, _, _ := LastFatal(p, 0); first != "" {
		t.Errorf("a later line: %q", first)
	}
	// Blank lines after it are fine.
	p = write(t, fatal+"\n\n")
	if first, _, _ := LastFatal(p, 0); first == "" {
		t.Error("blank lines after the failure")
	}

	// The offset is honoured: a failure before it does not count.
	old := fatal + log1
	p = write(t, old)
	if first, _, _ := LastFatal(p, int64(len(old))); first != "" {
		t.Errorf("before the offset: %q", first)
	}
	if err := os.WriteFile(p, []byte(old+"bwfd: new one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if first, _, _ := LastFatal(p, int64(len(old))); first != "new one" {
		t.Errorf("after the offset: %q", first)
	}

	// A log with the setup token and a fatal line returns only the fatal text.
	p = write(t, "time=x level=INFO msg=\"setup token\" setup_token=SECRET123\n"+fatal)
	first, rest, _ = LastFatal(p, 0)
	if strings.Contains(first+strings.Join(rest, ""), "SECRET123") || first == "" {
		t.Errorf("token leak or no text: %q %q", first, rest)
	}

	// A log over 64 KiB: the failure at the end is found; one at the start is out of reach.
	big := "bwfd: too old\n" + strings.Repeat("time=x level=INFO msg=\"a line of the log\"\n", 3000) + fatal
	p = write(t, big)
	if first, _, _ := LastFatal(p, 0); first != "this data directory belongs to a server." {
		t.Errorf("big log: %q", first)
	}
	p = write(t, "bwfd: too old\n"+strings.Repeat("x\n", 70000))
	if first, _, _ := LastFatal(p, 0); first != "" {
		t.Errorf("old failure beyond 64 KiB: %q", first)
	}

	// A missing file.
	if _, _, err := LastFatal(filepath.Join(t.TempDir(), "none"), 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
}

func TestParse(t *testing.T) {
	first, rest := Parse("bwfd: a\r\n  b\r\n")
	if first != "a" || len(rest) != 1 || rest[0] != "b" {
		t.Errorf("%q %q", first, rest)
	}
	if first, _ := Parse("nothing here\n"); first != "" {
		t.Errorf("no block: %q", first)
	}
}

// TestOpenAppend: the directory is made, the file appended to, and a
// file of RotateSize or more renamed to .1 first.
func TestOpenAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "bwfd.log")
	for _, line := range []string{"one\n", "two\n"} {
		f, err := OpenAppend(path)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(line)
		f.Close()
	}
	if b, _ := os.ReadFile(path); string(b) != "one\ntwo\n" {
		t.Fatalf("log %q", b)
	}
	if err := os.Truncate(path, RotateSize); err != nil {
		t.Fatal(err)
	}
	f, err := OpenAppend(path)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Stat(path); err != nil || fi.Size() != 0 {
		t.Errorf("after rotation: %v %v", fi, err)
	}
	if fi, err := os.Stat(path + ".1"); err != nil || fi.Size() != RotateSize {
		t.Errorf("the rotated log: %v %v", fi, err)
	}
}
