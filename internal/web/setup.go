package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"fmt"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The setup token and the first-run state machine (contracts §20.7).

// tokenEncoding is RFC 4648 base32, lowercase, without padding.
var tokenEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// newSetupToken returns 20 random bytes as 32 base32 characters in 8
// groups of 4: "abcd-efgh-...".
func newSetupToken() (string, error) {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("web: random setup token: %w", err)
	}
	raw := tokenEncoding.EncodeToString(b[:])
	groups := make([]string, 0, 8)
	for i := 0; i < len(raw); i += 4 {
		groups = append(groups, raw[i:i+4])
	}
	return strings.Join(groups, "-"), nil
}

// normalizeToken removes spaces and "-" and lowercases.
func normalizeToken(s string) string {
	s = strings.ToLower(s)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
}

// setupTokenOK compares an entered token with the current one in
// constant time. It is false once a password exists.
func (s *Server) setupTokenOK(entered string) bool {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupToken == "" {
		return false
	}
	want := normalizeToken(s.setupToken)
	return subtle.ConstantTimeCompare([]byte(normalizeToken(entered)), []byte(want)) == 1
}

// voidSetupToken forgets the token once a password exists.
func (s *Server) voidSetupToken() {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	s.setupToken = ""
}

// firstRun reports state S0: no admin password yet.
func (s *Server) firstRun() bool { return s.admin.Admin().PasswordHash == "" }

// Wizard steps (contracts §20.7).
const (
	stepRole    = "/welcome/role" // a new system install only (§35.7)
	stepName    = "/welcome/name"
	stepFolders = "/welcome/folders"
	stepSheet   = "/welcome/sheet"
	stepFriend  = "/welcome/friend"
)

// wizardState is the wizard's progress, derived from the box's state.
type wizardState struct {
	Named, Folders, Sheet bool // W1, W2, W3 done
	Complete              bool
}

// SetupComplete is contracts §20.7's "setup complete": the wizard was
// finished, or the box has a set or a household key, a confirmed sheet and
// a partner (a box configured with the command line never sees the
// wizard). The daemon uses it for GET /v1/web too.
func SetupComplete(doneAt time.Time, hasSetOrKey, confirmed bool, partners int) bool {
	return !doneAt.IsZero() || (hasSetOrKey && confirmed && partners > 0)
}

// wizard derives the wizard's state from the admin record and a status.
func (s *Server) wizard(st localapi.Status) wizardState {
	rec := s.admin.Admin()
	w := wizardState{
		Named:   !rec.WizardNamedAt.IsZero(),
		Folders: len(st.Sets) > 0 || st.Recovery.Initialized,
		Sheet:   st.Recovery.Confirmed,
	}
	w.Complete = SetupComplete(rec.WizardDoneAt, w.Folders, w.Sheet, len(st.Partners))
	return w
}

// ready reports whether steps 1 to 3 are done, so that the wizard may be
// finished.
func (w wizardState) ready() bool { return w.Named && w.Folders && w.Sheet }

// next is the page of the first step not done, or "/" when complete.
func (w wizardState) next() string {
	switch {
	case w.Complete:
		return "/"
	case !w.Named:
		return stepName
	case !w.Folders:
		return stepFolders
	case !w.Sheet:
		return stepSheet
	}
	return stepFriend
}

// markWizard stores a wizard marker once (named or done).
func (s *Server) markWizard(done bool) error {
	now := s.now()
	return s.admin.UpdateAdmin(func(a *AdminRecord) error {
		if done {
			if a.WizardDoneAt.IsZero() {
				a.WizardDoneAt = now
			}
		} else if a.WizardNamedAt.IsZero() {
			a.WizardNamedAt = now
		}
		return nil
	})
}
