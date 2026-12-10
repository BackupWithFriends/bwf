package daemon

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The caller checks of a system install (contracts §35.4). The decisions
// are here, built on every system and tested with fake tokens and a fake
// dsmemberutil; access_windows.go and access_darwin.go only read the
// caller's token or user id.

// Well-known Windows security identifiers.
const (
	sidLocalSystem        = "S-1-5-18"
	sidAdministrators     = "S-1-5-32-544"
	sidAuthenticatedUsers = "S-1-5-11"
)

// tokenGroup is one group of a Windows access token: its SID and its
// attributes (SE_GROUP_ENABLED, SE_GROUP_USE_FOR_DENY_ONLY, ...).
type tokenGroup struct {
	SID        string
	Attributes uint32
}

// tokenReader reads a caller's Windows access token: the real token in
// access_windows.go, a fake in tests.
type tokenReader interface {
	// User is the token's user SID.
	User() (string, error)
	// Groups are the token's groups.
	Groups() ([]tokenGroup, error)
}

// tokenIsAdmin decides a Windows caller: the token's user is the service
// account (serviceSID), or the Administrators group is among its groups
// with any attributes, so that a UAC-filtered token (the group present
// for deny only) counts: an administrator needs no "Run as
// administrator" to use bwf. Anything that cannot be read is no.
func tokenIsAdmin(tok tokenReader, serviceSID string) bool {
	if user, err := tok.User(); err == nil && user != "" && user == serviceSID {
		return true
	}
	groups, err := tok.Groups()
	if err != nil {
		return false
	}
	for _, g := range groups {
		if g.SID == sidAdministrators {
			return true
		}
	}
	return false
}

// macOS: the admin group, and how long a membership answer is kept.
const (
	darwinAdminGID      = 80
	adminMembershipTTL  = 60 * time.Second
	adminMembershipWait = 5 * time.Second
	dsmemberutilPath    = "/usr/bin/dsmemberutil"
	dsmemberutilYes     = "user is a member of the group"
)

// adminMembership decides a macOS caller by user id: root, the service
// account, or a member of the admin group (gid 80). os/user cannot
// answer membership with CGO_ENABLED=0 (macOS keeps it in Directory
// Services), so it asks dsmemberutil and keeps each answer for
// adminMembershipTTL. A failure is no, and is not kept.
type adminMembership struct {
	// run runs "dsmemberutil checkmembership -u UID -g 80" and returns
	// its output; a fake in tests.
	run func(ctx context.Context, uid int) (string, error)
	now func() time.Time

	mu    sync.Mutex
	cache map[int]membershipAnswer
}

type membershipAnswer struct {
	admin bool
	at    time.Time
}

// newAdminMembership returns the real check.
func newAdminMembership() *adminMembership {
	return &adminMembership{run: runDsmemberutil, now: time.Now}
}

// runDsmemberutil asks Directory Services whether uid is in the admin
// group.
func runDsmemberutil(ctx context.Context, uid int) (string, error) {
	out, err := exec.CommandContext(ctx, dsmemberutilPath, "checkmembership",
		"-u", strconv.Itoa(uid), "-g", strconv.Itoa(darwinAdminGID)).Output()
	return string(out), err
}

// uidIsAdmin reports whether uid may use every route; serviceUID is the
// account bwfd runs as. A negative uid (unknown) is no.
func (m *adminMembership) uidIsAdmin(uid, serviceUID int) bool {
	switch {
	case uid < 0:
		return false
	case uid == 0 || uid == serviceUID:
		return true
	}
	now := m.now()
	m.mu.Lock()
	if a, ok := m.cache[uid]; ok && now.Sub(a.at) < adminMembershipTTL && !now.Before(a.at) {
		m.mu.Unlock()
		return a.admin
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), adminMembershipWait)
	defer cancel()
	out, err := m.run(ctx, uid)
	if err != nil {
		return false
	}
	admin := strings.TrimSpace(out) == dsmemberutilYes
	m.mu.Lock()
	if m.cache == nil {
		m.cache = make(map[int]membershipAnswer)
	}
	m.cache[uid] = membershipAnswer{admin: admin, at: now}
	m.mu.Unlock()
	return admin
}
