package storage

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

var addrDev = netip.MustParseAddr("fd44:4444:4444:4444:4444:4444:4444:4444")

const idDev = "dddddddddddddddddddddddddddddddd"

// deviceRepo makes a device repository with restic's layout and a config,
// as the box's restic init leaves it, and returns it with a settable
// access level.
func deviceRepo(t *testing.T, s *Service, p DevicePolicy, cap func() uint64) (*DeviceRepo, string, *atomic.Int32) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "sets", idDev, "repo")
	for _, sub := range []string{"data", "index", "keys", "locks", "snapshots"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("box-made config"), 0o600); err != nil {
		t.Fatal(err)
	}
	var acc atomic.Int32
	acc.Store(int32(DeviceBackup))
	d, err := s.AddDevice(context.Background(), idDev, addrDev, dir, p,
		func() DeviceAccess { return DeviceAccess(acc.Load()) }, cap)
	if err != nil {
		t.Fatal(err)
	}
	return d, dir, &acc
}

func TestDevicePolicyTable(t *testing.T) {
	s, _ := newService(t)
	_, dir, acc := deviceRepo(t, s, DevicePolicy{}, nil)
	data, dataID := object("data", 5000)
	snap, snapID := object("snap", 300)
	lock, lockID := object("lock", 100)
	key, keyID := object("key", 100)

	// Backup: new objects are stored, hashes checked.
	if w := do(t, s, addrDev, "POST", "/data/"+dataID, data, 0); w.Code != 200 {
		t.Fatalf("store data: %d %s", w.Code, w.Body)
	}
	if w := do(t, s, addrDev, "POST", "/snapshots/"+snapID, snap, 0); w.Code != 200 {
		t.Fatalf("store snapshot: %d", w.Code)
	}
	_, otherID := object("other", 10)
	if w := do(t, s, addrDev, "POST", "/index/"+otherID, data, 0); w.Code == 200 {
		t.Fatal("an upload whose content does not match its name was stored")
	}

	type row struct {
		method, path string
		body         []byte
		backup, read int
		msg          string
	}
	rows := []row{
		{"GET", "/config", nil, 200, 200, ""},
		{"HEAD", "/config", nil, 200, 200, ""},
		{"GET", "/data/", nil, 200, 200, ""},
		{"GET", "/snapshots/", nil, 200, 200, ""},
		{"GET", "/data/" + dataID, nil, 200, 200, ""},
		{"HEAD", "/snapshots/" + snapID, nil, 200, 200, ""},
		// Overwrites and deletes: append-only.
		{"POST", "/data/" + dataID, data, 403, 403, msgAppendOnly},
		{"POST", "/snapshots/" + snapID, snap, 403, 403, msgAppendOnly},
		{"DELETE", "/data/" + dataID, nil, 403, 403, msgAppendOnly},
		{"DELETE", "/snapshots/" + snapID, nil, 403, 403, msgAppendOnly},
		{"DELETE", "/config", nil, 403, 403, msgAppendOnly},
		{"DELETE", "/keys/" + keyID, nil, 403, 403, msgAppendOnly},
		// Keys and config are closed.
		{"POST", "/keys/" + keyID, key, 403, 403, msgKeysConfig},
		{"POST", "/config", []byte("x"), 403, 403, msgKeysConfig},
		{"POST", "/?create=true", nil, 403, 403, msgKeysConfig},
		// Other paths and methods.
		{"GET", "/sets/" + idA + "/config", nil, 404, 404, ""},
		{"GET", "/../config", nil, 404, 404, ""},
		{"GET", "//config", nil, 404, 404, ""},
		{"GET", "/data/zz", nil, 404, 404, ""},
		{"PUT", "/config", nil, 405, 405, ""},
		{"POST", "/data/", nil, 405, 405, ""},
	}
	for _, level := range []DeviceAccess{DeviceBackup, DeviceRead} {
		acc.Store(int32(level))
		for _, r := range rows {
			want := r.backup
			if level == DeviceRead {
				want = r.read
			}
			w := do(t, s, addrDev, r.method, r.path, r.body, 0)
			if w.Code != want || (r.msg != "" && !strings.Contains(w.Body.String(), r.msg)) {
				t.Errorf("access %d: %s %s = %d %q, want %d %q", level, r.method, r.path, w.Code, w.Body, want, r.msg)
			}
		}
	}
	// A read session cannot add objects, but can take and drop its lock.
	acc.Store(int32(DeviceRead))
	_, newID := object("new", 100)
	if w := do(t, s, addrDev, "POST", "/index/"+newID, []byte(strings.Repeat("new", 34)[:100]), 0); w.Code != 403 {
		t.Fatalf("read session stored an object: %d", w.Code)
	}
	if w := do(t, s, addrDev, "POST", "/locks/"+lockID, lock, 0); w.Code != 200 {
		t.Fatalf("read session lock: %d %s", w.Code, w.Body)
	}
	if w := do(t, s, addrDev, "DELETE", "/locks/"+lockID, nil, 0); w.Code != 200 {
		t.Fatalf("read session unlock: %d", w.Code)
	}

	// No session: everything 403, also paths that would be 404.
	acc.Store(int32(DeviceNone))
	for _, r := range rows {
		w := do(t, s, addrDev, r.method, r.path, r.body, 0)
		if w.Code != 403 || !strings.Contains(w.Body.String(), msgNoSession) {
			t.Errorf("no session: %s %s = %d %q", r.method, r.path, w.Code, w.Body)
		}
	}
	// Nothing was deleted or overwritten.
	for _, f := range []string{filepath.Join("data", dataID[:2], dataID), filepath.Join("snapshots", snapID), "config"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "config")); string(b) != "box-made config" {
		t.Error("config changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "keys", keyID)); err == nil {
		t.Error("a key was stored")
	}
}

// TestDeviceIsolation: a device reaches only its own repository; a
// partner's address never reaches a device's, and the reverse.
func TestDeviceIsolation(t *testing.T) {
	s, _ := newService(t)
	mustAdd(t, s, idA, addrA, Policy{QuotaBytes: 1 << 20})
	initRepo(t, s, addrA)
	snapA, snapAID := object("partner", 200)
	if w := do(t, s, addrA, "POST", "/snapshots/"+snapAID, snapA, 0); w.Code != 200 {
		t.Fatalf("friend store: %d", w.Code)
	}
	_, devDir, _ := deviceRepo(t, s, DevicePolicy{}, nil)
	snapD, snapDID := object("device", 200)
	if w := do(t, s, addrDev, "POST", "/snapshots/"+snapDID, snapD, 0); w.Code != 200 {
		t.Fatalf("client store: %d", w.Code)
	}
	// The device sees its own snapshot only.
	if got := list(t, s, addrDev, "snapshots"); len(got) != 1 || got[0] != snapDID {
		t.Fatalf("client listing %v", got)
	}
	if w := do(t, s, addrDev, "GET", "/snapshots/"+snapAID, nil, 0); w.Code != 404 {
		t.Fatalf("client read the friend's snapshot: %d", w.Code)
	}
	// The partner sees its own only, and cannot reach the device's.
	if got := list(t, s, addrA, "snapshots"); len(got) != 1 || got[0] != snapAID {
		t.Fatalf("friend listing %v", got)
	}
	if w := do(t, s, addrA, "GET", "/snapshots/"+snapDID, nil, 0); w.Code != 404 {
		t.Fatalf("friend read the client's snapshot: %d", w.Code)
	}
	// Another address reaches nothing.
	if w := do(t, s, addrX, "GET", "/config", nil, 0); w.Code != 403 {
		t.Fatalf("stranger: %d", w.Code)
	}
	// A device address cannot be registered as a partner, nor the reverse.
	if _, err := s.Add(context.Background(), idB, addrDev, Policy{}, HoldRule{}, Hooks{}); err == nil {
		t.Fatal("a friend was registered on a client's address")
	}
	if _, err := s.AddDevice(context.Background(), idB, addrA, devDir, DevicePolicy{},
		func() DeviceAccess { return DeviceBackup }, nil); err == nil {
		t.Fatal("a client was registered on a friend's address")
	}
	// After RemoveDevice the device reaches nothing.
	s.RemoveDevice(idDev)
	if w := do(t, s, addrDev, "GET", "/config", nil, 0); w.Code != 403 {
		t.Fatalf("removed client: %d", w.Code)
	}
}

func TestDeviceQuotaAndCap(t *testing.T) {
	s, _ := newService(t)
	full := 0
	d, _, _ := deviceRepo(t, s, DevicePolicy{QuotaBytes: 3 * AllocUnit}, nil)
	d.SetOnFull(func(bool) { full++ })
	used0, _ := d.Usage() // the config
	if used0 != AllocUnit {
		t.Fatalf("initial usage %d", used0)
	}
	a, aID := object("a", 100)
	if w := do(t, s, addrDev, "POST", "/data/"+aID, a, 0); w.Code != 200 {
		t.Fatalf("first: %d", w.Code)
	}
	b, bID := object("b", 2*AllocUnit)
	w := do(t, s, addrDev, "POST", "/data/"+bID, b, 0)
	if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "this computer's space on the server is full") {
		t.Fatalf("over quota: %d %q", w.Code, w.Body)
	}
	if full != 1 {
		t.Fatalf("onFull called %d times", full)
	}
	if used, files := d.Usage(); used != 2*AllocUnit || files != 2 {
		t.Fatalf("usage %d %d", used, files)
	}
	// No Content-Length: 411.
	if w := do(t, s, addrDev, "POST", "/data/"+bID, b, -1); w.Code != http.StatusLengthRequired {
		t.Fatalf("no length: %d", w.Code)
	}
	// The box-wide cap: room for nothing more.
	d.SetPolicy(DevicePolicy{})
	s.RemoveDevice(idDev)
	var room atomic.Uint64
	room.Store(math.MaxUint64)
	d2, _, _ := deviceRepo(t, s, DevicePolicy{}, func() uint64 { return room.Load() })
	if w := do(t, s, addrDev, "POST", "/data/"+bID, b, 0); w.Code != 200 {
		t.Fatalf("no cap: %d", w.Code)
	}
	room.Store(AllocUnit)
	c, cID := object("c", 2*AllocUnit)
	if w := do(t, s, addrDev, "POST", "/data/"+cID, c, 0); w.Code != 507 || !strings.Contains(w.Body.String(), "the server's space for clients is full") {
		t.Fatalf("cap: %d %q", w.Code, w.Body)
	}
	// The cap function may read every device's usage without deadlock.
	room.Store(math.MaxUint64)
	d3cap := func() uint64 { return 1<<40 - s.DeviceUsage() }
	s.RemoveDevice(idDev)
	_, _, _ = deviceRepo(t, s, DevicePolicy{}, d3cap)
	if w := do(t, s, addrDev, "POST", "/data/"+cID, c, 0); w.Code != 200 {
		t.Fatalf("cap reading usage: %d", w.Code)
	}
	_ = d2
}

func TestDeviceRescanAndCloseConns(t *testing.T) {
	s, dir, _ := deviceRepo2(t)
	d := s.Device(idDev)
	// A box-side write (retention, init) is picked up by Rescan.
	if err := os.WriteFile(filepath.Join(dir, "index", strings.Repeat("e", 64)), make([]byte, 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Rescan(); err != nil {
		t.Fatal(err)
	}
	if used, files := d.Usage(); used != 3*AllocUnit || files != 2 {
		t.Fatalf("after rescan %d %d", used, files)
	}
	d.CloseConns() // with no connections: nothing to do, no panic
	if s.Device("ffffffffffffffffffffffffffffffff") != nil {
		t.Fatal("unknown client found")
	}
}

func deviceRepo2(t *testing.T) (*Service, string, *atomic.Int32) {
	s, _ := newService(t)
	_, dir, acc := deviceRepo(t, s, DevicePolicy{}, nil)
	return s, dir, acc
}

var addrDev2 = netip.MustParseAddr("fd55:5555:5555:5555:5555:5555:5555:5555")

const idDev2 = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

// TestDeviceCannotReachAnotherDevicesSet: two devices on one box; neither
// can list, read, add to or remove locks in the other's repository.
func TestDeviceCannotReachAnotherDevicesSet(t *testing.T) {
	s, _ := newService(t)
	_, dir1, _ := deviceRepo(t, s, DevicePolicy{}, nil)
	dir2 := filepath.Join(t.TempDir(), "sets", idDev2, "repo")
	for _, sub := range []string{"data", "index", "keys", "locks", "snapshots"} {
		os.MkdirAll(filepath.Join(dir2, sub), 0o700)
	}
	os.WriteFile(filepath.Join(dir2, "config"), []byte("second config"), 0o600)
	if _, err := s.AddDevice(context.Background(), idDev2, addrDev2, dir2, DevicePolicy{},
		func() DeviceAccess { return DeviceBackup }, nil); err != nil {
		t.Fatal(err)
	}
	snap1, snap1ID := object("one", 300)
	snap2, snap2ID := object("two", 300)
	lock2, lock2ID := object("lock-two", 120)
	if w := do(t, s, addrDev, "POST", "/snapshots/"+snap1ID, snap1, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := do(t, s, addrDev2, "POST", "/snapshots/"+snap2ID, snap2, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := do(t, s, addrDev2, "POST", "/locks/"+lock2ID, lock2, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got := list(t, s, addrDev, "snapshots"); len(got) != 1 || got[0] != snap1ID {
		t.Fatalf("client 1 sees %v", got)
	}
	if got := list(t, s, addrDev, "locks"); len(got) != 0 {
		t.Fatalf("client 1 sees locks %v", got)
	}
	if w := do(t, s, addrDev, "GET", "/snapshots/"+snap2ID, nil, 0); w.Code != 404 {
		t.Fatalf("client 1 read client 2's snapshot: %d", w.Code)
	}
	// rest-server may answer a missing lock either way; what matters is
	// that device 2's lock is still there.
	do(t, s, addrDev, "DELETE", "/locks/"+lock2ID, nil, 0)
	if _, err := os.Stat(filepath.Join(dir2, "locks", lock2ID)); err != nil {
		t.Fatal("client 1 removed client 2's lock")
	}
	if b, _ := os.ReadFile(filepath.Join(dir1, "config")); string(b) != "box-made config" {
		t.Fatal("client 1's config changed")
	}
	if _, err := os.Stat(filepath.Join(dir1, "snapshots", snap2ID)); err == nil {
		t.Fatal("client 2's snapshot landed in client 1's repository")
	}
}

// TestDeviceConcurrentSameUpload: two uploads of one new object at once
// store and count it once.
func TestDeviceConcurrentSameUpload(t *testing.T) {
	s, _ := newService(t)
	d, _, _ := deviceRepo(t, s, DevicePolicy{}, nil)
	data, id := object("same", 200000)
	before, _ := d.Usage()
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = do(t, s, addrDev, "POST", "/data/"+id, data, 0).Code
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("codes %v", codes)
	}
	after, files := d.Usage()
	if after-before != uint64(Charge(int64(len(data)))) || files != 2 {
		t.Fatalf("counted %d bytes, %d files", after-before, files)
	}
}

// TestDeviceLockAtFullQuota: with the quota reached, a read session can
// still take and drop its lock (restic snapshots, ls and restore lock),
// within a bound.
func TestDeviceLockAtFullQuota(t *testing.T) {
	s, dir := newService(t)
	_ = dir
	d, rdir, acc := deviceRepo(t, s, DevicePolicy{QuotaBytes: AllocUnit}, nil)
	_ = d
	acc.Store(int32(DeviceRead))
	lock, lockID := object("lock", 250)
	if w := do(t, s, addrDev, "POST", "/locks/"+lockID, lock, 0); w.Code != 200 {
		t.Fatalf("lock at full quota: %d %s", w.Code, w.Body)
	}
	if w := do(t, s, addrDev, "DELETE", "/locks/"+lockID, nil, 0); w.Code != 200 {
		t.Fatalf("unlock: %d", w.Code)
	}
	// A large "lock" is not free.
	big, bigID := object("biglock", 5000)
	if w := do(t, s, addrDev, "POST", "/locks/"+bigID, big, 0); w.Code != 507 {
		t.Fatalf("large lock at full quota: %d", w.Code)
	}
	// At most maxFreeLockFiles free locks.
	for i := 0; i < maxFreeLockFiles; i++ {
		os.WriteFile(filepath.Join(rdir, "locks", fmt.Sprintf("%064x", i)), []byte("x"), 0o600)
	}
	if w := do(t, s, addrDev, "POST", "/locks/"+lockID, lock, 0); w.Code != 507 {
		t.Fatalf("lock beyond the bound: %d", w.Code)
	}
}
