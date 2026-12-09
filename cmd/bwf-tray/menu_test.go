package main

import (
	"strconv"
	"testing"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// fakeMenu records what buildMenu adds: "-" for a separator, the item's
// number otherwise ("c" after a checkbox).
type fakeMenu struct{ got []string }

func (f *fakeMenu) AddSeparator() { f.got = append(f.got, "-") }
func (f *fakeMenu) AddItem(id tray.ItemID, checkbox bool) {
	s := strconv.Itoa(int(id))
	if checkbox {
		s += "c"
	}
	f.got = append(f.got, s)
}

// TestBuildSeparators: two separators, before "Connect to a box…" (the
// first action) and before the first checkbox, "Notifications"
// (contracts §28.0.1).
func TestBuildSeparators(t *testing.T) {
	var f fakeMenu
	buildMenu(&f)
	if len(f.got) != int(tray.NumItems)+2 {
		t.Fatalf("%d entries, want %d: %v", len(f.got), tray.NumItems+2, f.got)
	}
	var seps []int
	for i, s := range f.got {
		if s == "-" {
			seps = append(seps, i)
		}
	}
	if len(seps) != 2 {
		t.Fatalf("separators at %v, want 2: %v", seps, f.got)
	}
	if next := f.got[seps[0]+1]; next != strconv.Itoa(int(tray.ItemConnect)) {
		t.Errorf("the first separator is before %s, not ItemConnect: %v", next, f.got)
	}
	if next := f.got[seps[1]+1]; next != strconv.Itoa(int(tray.ItemNotify))+"c" {
		t.Errorf("the second separator is before %s, not the first checkbox: %v", next, f.got)
	}
	for i, s := range f.got[:seps[1]] {
		if len(s) > 0 && s[len(s)-1] == 'c' {
			t.Errorf("a checkbox (%s) at %d before the second separator", s, i)
		}
	}
}
