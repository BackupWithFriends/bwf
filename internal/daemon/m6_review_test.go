package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The quota_my_data reading from a stopped copy says what the user can do
// in this version: no "507", no "ask for more space" (no command changes
// the space offered after pairing).
func TestQuotaFullMessageIsActionable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	bobID := strings.Repeat("b", 32)
	set := testSet(1, "Photos", now.Add(-time.Hour), bobID)
	st, p := testSetState(now, set)
	d := &Daemon{runner: newRunner()}
	d.live(set.ID).mirrors[bobID] = &mirrorLive{state: localapi.MirrorQuotaFull}
	obs := []alert.Observation{{Key: alert.Key{Condition: alert.QuotaMyData}, Reading: alert.Off}}
	d.quotaFullFromMirror(st.Settings.Alerts, st, p, obs)
	msg := obs[0].Message
	if obs[0].Reading != alert.On || !strings.Contains(msg, `"Photos"`) || !strings.Contains(msg, "Choose fewer folders") ||
		strings.Contains(msg, "507") || strings.Contains(msg, "more space") {
		t.Errorf("quota_my_data from a stopped copy: %v %q", obs[0].Reading, msg)
	}
}

// The their_data warning about an uninitialised "default" repository is
// only for a partner that does not use sets (hasSets false: an older bwf
// that stores no sets).
func TestTheirDefaultWarningOnlyWithoutSets(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	v := localapi.DataView{Repositories: []localapi.RepoStatus{{ID: "default"}}}
	if ws := warningsFor(localapi.SideTheirData, "Bob", v, true, 90, now); len(ws) != 0 {
		t.Errorf("a friend with sets: %+v", ws)
	}
	if ws := warningsFor(localapi.SideTheirData, "Bob", v, false, 90, now); len(ws) != 1 || ws[0].Code != localapi.WarnNotInitialized {
		t.Errorf("a friend without sets: %+v", ws)
	}
}
