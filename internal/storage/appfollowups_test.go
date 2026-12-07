package storage

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestFirstData: an area "holds data" once a non-empty file is under
// data/, index/ or snapshots/ of any repository, served or held
// (contracts §25.6.1). The first such upload calls OnFirstData once,
// before the answer; config, keys and locks do not count; a restart finds
// it again on disk, also when the data is only held.
func TestFirstData(t *testing.T) {
	s, dir := newService(t)
	var calls atomic.Int32
	clk := &fakeClock{t: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}
	r, err := s.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24}, HoldRule{Hold: 30 * day},
		Hooks{Now: clk.Now, OnFirstData: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	if r.HasData() {
		t.Fatal("an empty area holds data")
	}
	set := sid(1)
	initRepo(t, s, addrA)
	initSet(t, s, addrA, set)
	for _, p := range []string{"/config", "/sets/" + set + "/config"} {
		if w := do(t, s, addrA, "POST", p, []byte("cfg"), 0); w.Code != 200 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	for _, typ := range []string{"keys", "locks"} {
		if code, _ := upload(t, s, addrA, "", typ, typ, 100); code != 200 {
			t.Fatalf("%s: %d", typ, code)
		}
	}
	if r.HasData() || calls.Load() != 0 {
		t.Fatalf("config, keys and locks count as data: %v, %d calls", r.HasData(), calls.Load())
	}
	// The first data, in a set's repository: one call, before the answer.
	code, name := upload(t, s, addrA, "/sets/"+set, "data", "first", 3000)
	if code != 200 || !r.HasData() || calls.Load() != 1 {
		t.Fatalf("first data: %d, %v, %d calls", code, r.HasData(), calls.Load())
	}
	if code, _ := upload(t, s, addrA, "", "snapshots", "more", 300); code != 200 || calls.Load() != 1 {
		t.Fatalf("more data: %d, %d calls", code, calls.Load())
	}

	// Deleting everything moves it to the hold: still data on disk.
	for _, p := range []string{"/sets/" + set + "/data/" + name} {
		if w := do(t, s, addrA, "DELETE", p, nil, 0); w.Code != 200 {
			t.Fatalf("DELETE %s: %d", p, w.Code)
		}
	}
	s.Remove(idA)
	s2, err := New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	r2, err := s2.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24}, HoldRule{Hold: 30 * day},
		Hooks{Now: clk.Now, OnFirstData: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.HasData() {
		t.Fatal("a restart does not find the data")
	}
	if code, _ := upload(t, s2, addrA, "", "index", "idx", 300); code != 200 || calls.Load() != 1 {
		t.Fatalf("after a restart an upload called OnFirstData again: %d, %d calls", code, calls.Load())
	}

	// Only held data (the served files gone): the scan still counts it.
	area := filepath.Join(dir, idA)
	c, err := scanArea(context.Background(), area, nil, false, nil)
	if err != nil || !c.hasData {
		t.Fatalf("scan: %v, hasData %v", err, c.hasData)
	}
}

// TestFirstDataKinds: each kind of first upload on its own, in a fresh
// area (contracts §25.6.1): a snapshots file alone and an index file
// alone are data; an empty data file is not. The start scan applies the
// same definition to files already on disk, served or held.
func TestFirstDataKinds(t *testing.T) {
	for _, c := range []struct {
		typ  string
		size int
		data bool
	}{
		{"snapshots", 300, true},
		{"index", 300, true},
		{"data", 0, false},
		{"keys", 300, false},
	} {
		t.Run(c.typ+"/upload", func(t *testing.T) {
			s, _ := newService(t)
			var calls atomic.Int32
			r, err := s.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24}, HoldRule{Hold: 30 * day},
				Hooks{OnFirstData: func() { calls.Add(1) }})
			if err != nil {
				t.Fatal(err)
			}
			initRepo(t, s, addrA)
			code, _ := upload(t, s, addrA, "", c.typ, "only "+c.typ, c.size)
			if code != 200 {
				t.Fatalf("upload of %d bytes under %s: %d", c.size, c.typ, code)
			}
			want := int32(0)
			if c.data {
				want = 1
			}
			if r.HasData() != c.data || calls.Load() != want {
				t.Fatalf("a first upload of %d bytes under %s: HasData %v, %d OnFirstData calls; want %v", c.size, c.typ, r.HasData(), calls.Load(), c.data)
			}
		})
		for _, where := range []string{"", "sets/" + sid(1) + "/", HoldDir + "/default/"} {
			t.Run(c.typ+"/scan/"+where, func(t *testing.T) {
				area := t.TempDir()
				dir := filepath.Join(area, filepath.FromSlash(where), c.typ, "ab")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "abcd"), make([]byte, c.size), 0o600); err != nil {
					t.Fatal(err)
				}
				counts, err := scanArea(context.Background(), area, nil, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				if counts.hasData != c.data {
					t.Fatalf("scan of one %d-byte file under %s%s: hasData %v, want %v", c.size, where, c.typ, counts.hasData, c.data)
				}
			})
		}
	}
}

// TestObjectTypeOf: the object type of an area-relative path.
func TestObjectTypeOf(t *testing.T) {
	for rel, want := range map[string]string{
		"config":                             "",
		"data/ab/abcd":                       "data",
		"snapshots/abcd":                     "snapshots",
		"sets/" + sid(1) + "/index/abcd":     "index",
		"sets/" + sid(1) + "/config":         "",
		HoldDir + "/default/data/ab/abcd":    "data",
		HoldDir + "/" + sid(1) + "/keys/abc": "keys",
	} {
		if got := objectTypeOf(filepath.FromSlash(rel)); got != want {
			t.Errorf("objectTypeOf(%q) = %q, want %q", rel, got, want)
		}
	}
}
