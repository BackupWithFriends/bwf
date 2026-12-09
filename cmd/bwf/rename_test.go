package main

import (
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// TestFriendRename: bwf friend rename OLD NEW and ID NEW call
// PUT /v1/partners/{ref}/name and say what changed (contracts §33).
func TestFriendRename(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/partners/Box B", 200, localapi.Partner{ID: "0123456789abcdef0123456789abcdef", Name: "Box B", DisplayName: "Box B"})
	f.Set("GET /v1/partners/0123", 200, localapi.Partner{ID: "0123456789abcdef0123456789abcdef", Name: "Box B", DisplayName: "Box B"})
	f.Set("PUT /v1/partners/Box B/name", 200, localapi.Partner{ID: "0123456789abcdef0123456789abcdef", Name: "Server B", DisplayName: "Box B"})
	f.Set("PUT /v1/partners/0123/name", 200, localapi.Partner{ID: "0123456789abcdef0123456789abcdef", Name: "Server B", DisplayName: "Box B"})

	code, out, errs := runCLI(t, env, "", "friend", "rename", "Box B", "Server B")
	if code != 0 || !strings.Contains(out, "Box B is now called Server B") || !strings.Contains(out, "01234567") {
		t.Fatalf("by name: %d %q %q", code, out, errs)
	}
	calls := f.Calls()
	if last := calls[len(calls)-1]; last.Method != "PUT" || last.Path != "/v1/partners/Box B/name" || last.Body != `{"name":"Server B"}` {
		t.Errorf("call: %+v", last)
	}
	code, out, errs = runCLI(t, env, "", "friend", "rename", "0123", "Server B", "--json")
	if code != 0 || !strings.Contains(out, `"name": "Server B"`) {
		t.Fatalf("by id, json: %d %q %q", code, out, errs)
	}

	// An error from the daemon is shown; the exit status is not 0.
	f.SetError("PUT /v1/partners/Box B/name", 409, "conflict", "another friend is already called X")
	code, _, errs = runCLI(t, env, "", "friend", "rename", "Box B", "X")
	if code == 0 || !strings.Contains(errs, "another friend is already called X") {
		t.Errorf("conflict: %d %q", code, errs)
	}
	// Missing name: usage, no call.
	f.ResetCalls()
	code, _, errs = runCLI(t, env, "", "friend", "rename", "Box B")
	if code == 0 {
		t.Errorf("one argument: %d %q", code, errs)
	}
	for _, c := range f.Calls() {
		if c.Method == "PUT" {
			t.Errorf("a rename call with one argument: %+v", c)
		}
	}
}

// TestFriendNamedRename: a friend called "rename" is still reachable.
func TestFriendNamedRename(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/partners/rename", 200, localapi.Partner{ID: "p1", Name: "rename", DisplayName: "rename"})
	code, out, errs := runCLI(t, env, "", "friend", "rename", "--json")
	if code != 0 || !strings.Contains(out, `"name": "rename"`) {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}
