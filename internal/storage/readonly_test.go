package storage

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestReadOnlyPolicy: an ended pairing's area during its grace period
// (contracts §22.3.4, §22.10.3): every read and listing works, lock files
// can be made and removed (restic restore takes one), and every other
// write or delete is 403 with the text, in the default repository and in
// a set. Nothing goes to the hold. SetPolicy switches back.
func TestReadOnlyPolicy(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{QuotaBytes: 1 << 20})
	initRepo(t, s, addrA)
	set := "/sets/" + sid(1)
	initSet(t, s, addrA, sid(1))
	for _, prefix := range []string{"", set} {
		if w := do(t, s, addrA, "POST", prefix+"/config", []byte("cfg"), 0); w.Code != 200 {
			t.Fatalf("config %q: %d", prefix, w.Code)
		}
	}
	_, data := upload(t, s, addrA, "", "data", "d", 300)
	_, sdata := upload(t, s, addrA, set, "data", "s", 300)
	_, snap := upload(t, s, addrA, "", "snapshots", "n", 50)
	usedBefore := r.UsedBytes()

	until := time.Date(2027, 2, 1, 10, 0, 0, 0, time.UTC)
	r.SetPolicy(Policy{QuotaBytes: 999, ReadOnly: true, ReadOnlyUntil: until})
	if p := r.Policy(); !p.ReadOnly || p.QuotaBytes != 1<<20 || !p.ReadOnlyUntil.Equal(until) {
		t.Fatalf("policy %+v (quota must stay)", p)
	}
	if !r.Status().Repositories[0].AppendOnly {
		t.Error("a read-only area not reported append-only")
	}
	for _, prefix := range []string{"", set} {
		obj := data
		if prefix == set {
			obj = sdata
		}
		allowed := []struct{ method, path string }{
			{"GET", prefix + "/config"},
			{"HEAD", prefix + "/config"},
			{"GET", prefix + "/data/"},
			{"GET", prefix + "/data/" + obj},
			{"HEAD", prefix + "/data/" + obj},
			{"GET", prefix + "/locks/"},
		}
		for _, a := range allowed {
			if w := do(t, s, addrA, a.method, a.path, nil, 0); w.Code != 200 {
				t.Errorf("%s %s: %d", a.method, a.path, w.Code)
			}
		}
		code, lock := upload(t, s, addrA, prefix, "locks", "lock"+prefix, 20)
		if code != 200 {
			t.Errorf("lock upload %q: %d", prefix, code)
		}
		if w := do(t, s, addrA, "DELETE", prefix+"/locks/"+lock, nil, 0); w.Code != 200 {
			t.Errorf("lock delete %q: %d", prefix, w.Code)
		}
		refused := []struct {
			method, path string
			body         []byte
		}{
			{"POST", prefix + "/?create=true", nil},
			{"POST", prefix + "/config", []byte("cfg2")},
			{"DELETE", prefix + "/config", nil},
			{"DELETE", prefix + "/data/" + obj, nil},
			{"DELETE", prefix + "/snapshots/" + snap, nil},
			{"DELETE", prefix + "/locks/", nil},
			{"PUT", prefix + "/data/" + obj, nil},
		}
		for _, typ := range []string{"data", "index", "keys", "snapshots"} {
			b, name := object("new"+typ+prefix, 40)
			refused = append(refused, struct {
				method, path string
				body         []byte
			}{"POST", prefix + "/" + typ + "/" + name, b})
		}
		for _, rq := range refused {
			w := do(t, s, addrA, rq.method, rq.path, rq.body, 0)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "read-only until 2027-02-01 10:00 UTC") ||
				!strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
				t.Errorf("%s %s: %d %q", rq.method, rq.path, w.Code, w.Body)
			}
		}
	}
	// A set that does not exist cannot be created.
	if w := do(t, s, addrA, "POST", "/sets/"+sid(2)+"/?create=true", nil, 0); w.Code != http.StatusForbidden {
		t.Errorf("set create: %d", w.Code)
	}
	if got := r.SetIDs(); len(got) != 1 {
		t.Errorf("sets %v", got)
	}
	// Nothing went to the hold, nothing else was stored.
	if h := r.Status(); h.HeldFiles != 0 {
		t.Errorf("held %d", h.HeldFiles)
	}
	if r.UsedBytes() != usedBefore {
		t.Errorf("used %d, was %d", r.UsedBytes(), usedBefore)
	}
	// Kept until deleted: the other text.
	r.SetPolicy(Policy{ReadOnly: true})
	if w := do(t, s, addrA, "DELETE", "/data/"+data, nil, 0); !strings.Contains(w.Body.String(), "kept until this server's owner deletes it") {
		t.Errorf("text %q", w.Body)
	}
	// Back to normal: a delete goes to the hold again.
	r.SetPolicy(Policy{})
	if w := do(t, s, addrA, "DELETE", "/data/"+data, nil, 0); w.Code != 200 {
		t.Errorf("delete after resume: %d", w.Code)
	}
	if code, _ := upload(t, s, addrA, "", "data", "after", 40); code != 200 {
		t.Errorf("upload after resume: %d", code)
	}
}

func TestReadOnlyAllows(t *testing.T) {
	for path, want := range map[string]bool{
		"/locks/abc":                    true,
		"/sets/" + sid(1) + "/locks/x":  true,
		"/locks/":                       false,
		"/locks/a/b":                    false,
		"/sets/nothex/locks/x":          false,
		"/data/locks/x":                 false,
		"/sets/" + sid(1) + "/data/abc": false,
	} {
		for _, m := range []string{"POST", "DELETE"} {
			req, _ := http.NewRequest(m, "http://x"+path, nil)
			if got := readOnlyAllows(req); got != want {
				t.Errorf("%s %s = %v", m, path, got)
			}
		}
	}
}
