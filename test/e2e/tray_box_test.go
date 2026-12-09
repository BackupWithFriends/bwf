package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// TestTrayBox: on a box the tray shows the box's status (its friends),
// and no "Back up now" or pause (contracts §26.5.4); a click on them is
// ignored (that it sends nothing is internal/tray's TestPollBox). The box has no web UI, so "Open bwf" opens nothing and
// says how to turn the pages on.
func TestTrayBox(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startStorageBox("alice", 2)
	b := w.startStorageBox("bob", 3)
	w.pair(a, b, 1<<30, 1<<30)

	r := startTray(t, a)
	m := r.wait(60*time.Second, "the server's model", func(m tray.Model) string {
		if c := title(m, tray.ItemConn); c != "Friends: 1 of 1 connected" {
			return "conn " + c
		}
		return ""
	})
	// The headline is the box's state (a new friend's repository not
	// initialised yet is a warning); no run or pause item.
	if m.Items[tray.ItemBackupNow].Visible || m.Items[tray.ItemPause].Visible || !m.Items[tray.ItemOpen].Enabled ||
		title(m, tray.ItemHeadline) == "" || title(m, tray.ItemWarnings) == "" {
		t.Errorf("server model: %s", describe(m))
	}
	if !strings.HasPrefix(m.Tooltip, "bwf: ") {
		t.Errorf("tooltip %q", m.Tooltip)
	}

	// Hidden items: clicks are ignored (the loop takes them and moves on).
	r.click(tray.ItemBackupNow)
	r.click(tray.ItemPause)
	r.click(tray.ItemOpen)
	r.wait(30*time.Second, "the web_off notice", func(m tray.Model) string {
		if n := title(m, tray.ItemNotice); n != `bwf's web pages are off: bwf settings --web-listen ""` {
			return "notice " + n
		}
		return ""
	})
	if len(r.openedURLs()) != 0 {
		t.Errorf("opened %d addresses with the web UI off", len(r.openedURLs()))
	}
}
