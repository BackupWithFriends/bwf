package daemon

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// fakeToken is a Windows access token for tokenIsAdmin.
type fakeToken struct {
	user           string
	groups         []tokenGroup
	userErr, grErr error
}

func (f fakeToken) User() (string, error)         { return f.user, f.userErr }
func (f fakeToken) Groups() ([]tokenGroup, error) { return f.groups, f.grErr }

// Token group attributes (winnt.h).
const (
	seGroupMandatory        = 0x1
	seGroupEnabledByDefault = 0x2
	seGroupEnabled          = 0x4
	seGroupOwner            = 0x8
	seGroupUseForDenyOnly   = 0x10
)

const (
	testUserSID    = "S-1-5-21-1111111111-2222222222-3333333333-1001"
	testVirtualSID = "S-1-5-80-1111111111-2222222222-3333333333-4444444444-5555555555" // NT SERVICE\bwfd
	sidUsers       = "S-1-5-32-545"
)

// testIdentities are the callers of contracts §35.11, as Windows tokens
// seen by a service running as LocalSystem or as a virtual account.
var testIdentities = []struct {
	name      string
	tok       fakeToken
	service   string
	wantAdmin bool
}{
	{"administrator, elevated", fakeToken{user: testUserSID, groups: []tokenGroup{
		{sidUsers, seGroupMandatory | seGroupEnabledByDefault | seGroupEnabled},
		{sidAdministrators, seGroupMandatory | seGroupEnabledByDefault | seGroupEnabled | seGroupOwner},
	}}, sidLocalSystem, true},
	{"administrator, UAC-filtered (deny only)", fakeToken{user: testUserSID, groups: []tokenGroup{
		{sidUsers, seGroupMandatory | seGroupEnabledByDefault | seGroupEnabled},
		{sidAdministrators, seGroupUseForDenyOnly},
	}}, sidLocalSystem, true},
	{"the service account, LocalSystem", fakeToken{user: sidLocalSystem, groups: []tokenGroup{
		{sidAuthenticatedUsers, seGroupMandatory | seGroupEnabled},
	}}, sidLocalSystem, true},
	{"the service account, a virtual account", fakeToken{user: testVirtualSID, groups: []tokenGroup{
		{sidUsers, seGroupMandatory | seGroupEnabled},
	}}, testVirtualSID, true},
	{"standard user", fakeToken{user: testUserSID, groups: []tokenGroup{
		{sidUsers, seGroupMandatory | seGroupEnabledByDefault | seGroupEnabled},
		{sidAuthenticatedUsers, seGroupMandatory | seGroupEnabled},
	}}, sidLocalSystem, false},
	{"standard user, groups unreadable", fakeToken{user: testUserSID, grErr: errors.New("access denied")}, sidLocalSystem, false},
	{"unknown: nothing readable", fakeToken{userErr: errors.New("no token"), grErr: errors.New("no token")}, sidLocalSystem, false},
	{"unknown: empty user and no service SID", fakeToken{}, "", false},
}

// TestTokenIsAdmin: the Windows caller check with fake tokens.
func TestTokenIsAdmin(t *testing.T) {
	t.Parallel()
	for _, tc := range testIdentities {
		if got := tokenIsAdmin(tc.tok, tc.service); got != tc.wantAdmin {
			t.Errorf("%s: admin %v, want %v", tc.name, got, tc.wantAdmin)
		}
	}
}

// TestAdminMembership: the macOS caller check with a fake dsmemberutil:
// root and the service account without asking, the admin group by its
// answer, kept 60 s, failures not kept.
func TestAdminMembership(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	answers := map[int]string{
		501: "user is a member of the group\n",
		502: "user is not a member of the group\n",
		503: "",
	}
	fail := map[int]bool{504: true}
	m := &adminMembership{
		now: func() time.Time { return now },
		run: func(_ context.Context, uid int) (string, error) {
			calls.Add(1)
			if fail[uid] {
				return "", errors.New("exit status 64")
			}
			return answers[uid], nil
		},
	}
	for _, tc := range []struct {
		uid   int
		admin bool
	}{{0, true}, {600, true}, {-1, false}, {501, true}, {502, false}, {503, false}, {504, false}} {
		if got := m.uidIsAdmin(tc.uid, 600); got != tc.admin {
			t.Errorf("uid %d: admin %v, want %v", tc.uid, got, tc.admin)
		}
	}
	if n := calls.Load(); n != 4 {
		t.Errorf("dsmemberutil ran %d times, want 4 (not for root, the service account or an unknown uid)", n)
	}
	// Kept for 60 s: a change is not seen until then.
	answers[501], answers[502] = "user is not a member of the group\n", "user is a member of the group\n"
	now = now.Add(59 * time.Second)
	if !m.uidIsAdmin(501, 600) || m.uidIsAdmin(502, 600) || calls.Load() != 4 {
		t.Errorf("not kept: calls %d", calls.Load())
	}
	// A failure is asked again.
	delete(fail, 504)
	answers[504] = "user is a member of the group"
	if !m.uidIsAdmin(504, 600) || calls.Load() != 5 {
		t.Errorf("a failure was kept: calls %d", calls.Load())
	}
	now = now.Add(2 * time.Second)
	if m.uidIsAdmin(501, 600) || !m.uidIsAdmin(502, 600) || calls.Load() != 7 {
		t.Errorf("not asked again after 60 s: calls %d", calls.Load())
	}
}

// TestSystemInstallIdentities: the tiers with each identity of
// contracts §35.11, decided by the Windows check over fake tokens: the
// administrators and the service account use every route, the others
// the status routes only.
func TestSystemInstallIdentities(t *testing.T) {
	t.Parallel()
	var current atomic.Pointer[fakeToken]
	var service atomic.Value
	admin := testIdentities[0]
	current.Store(&admin.tok)
	service.Store(admin.service)
	w := newTestWorld(t)
	b := w.newBox("Alice", func(c *Config) {
		c.SystemInstall = true
		c.PeerAdmin = func(net.Conn) bool { return tokenIsAdmin(*current.Load(), service.Load().(string)) }
	})
	ctx := context.Background()
	for _, tc := range testIdentities {
		current.Store(&tc.tok)
		service.Store(tc.service)
		c := localapi.NewClient(b.cfg.SocketPath) // a new connection: checked again
		if _, err := c.Status(ctx); err != nil {
			t.Errorf("%s: status: %v", tc.name, err)
		}
		_, err := c.Settings(ctx)
		var ae *localapi.APIError
		switch {
		case tc.wantAdmin && err != nil:
			t.Errorf("%s: settings: %v", tc.name, err)
		case !tc.wantAdmin && (!errors.As(err, &ae) || ae.Code != localapi.CodeAdminOnly):
			t.Errorf("%s: settings: %v, want 403 admin_only", tc.name, err)
		}
		if !tc.wantAdmin && err != nil && !strings.Contains(err.Error(), "Only an administrator") {
			t.Errorf("%s: message %q", tc.name, err)
		}
	}
}
