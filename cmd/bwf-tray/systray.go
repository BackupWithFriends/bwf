//go:build !darwin || cgo

package main

import (
	"log/slog"
	"runtime"

	"fyne.io/systray"

	"github.com/backupwithfriends/bwf/internal/tray"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// systrayBackend draws the tray with fyne.io/systray (contracts
// §26.12.2): Linux through D-Bus (StatusNotifierItem), Windows through
// Win32, macOS through Cocoa (cgo).
type systrayBackend struct {
	log    *slog.Logger
	items  [tray.NumItems]*systray.MenuItem
	last   tray.Model
	clicks chan tray.ItemID
}

// newBackend refuses to start without a desktop session (on Linux, a
// D-Bus session bus), before the single-instance lock is taken.
func newBackend(log *slog.Logger) (tray.Backend, error) {
	if err := checkDesktop(); err != nil {
		return nil, err
	}
	return &systrayBackend{log: log, clicks: make(chan tray.ItemID)}, nil
}

// iconBytes: ICO on Windows (LoadImage), PNG elsewhere.
func iconBytes(s icons.State) []byte {
	if runtime.GOOS == "windows" {
		return icons.ICO(s)
	}
	return icons.PNG(s)
}

// Run shows the tray and blocks until Quit; it must run on the main
// goroutine (the library locks the main thread in its init).
func (b *systrayBackend) Run(ready func()) {
	systray.Run(func() {
		b.build()
		ready()
	}, func() {})
}

// build makes the menu (buildMenu). Every item starts hidden and
// disabled; the first Apply (after the first poll) shows them.
func (b *systrayBackend) build() {
	systray.SetIcon(iconBytes(icons.Busy))
	systray.SetTooltip("bwf")
	b.last.Icon = icons.Busy
	b.last.Tooltip = "bwf"
	buildMenu(b)
}

// AddSeparator is menuLayer's, for buildMenu.
func (b *systrayBackend) AddSeparator() { systray.AddSeparator() }

// AddItem is menuLayer's: a hidden, disabled item whose clicks reach
// Clicks (labels are never clicked).
func (b *systrayBackend) AddItem(id tray.ItemID, checkbox bool) {
	var it *systray.MenuItem
	if checkbox {
		it = systray.AddMenuItemCheckbox("", "", false)
	} else {
		it = systray.AddMenuItem("", "")
	}
	it.Disable()
	it.Hide()
	b.items[id] = it
	if !id.IsLabel() {
		go b.forward(id, it)
	}
}

// forward passes an item's clicks to Clicks.
func (b *systrayBackend) forward(id tray.ItemID, it *systray.MenuItem) {
	for range it.ClickedCh {
		b.clicks <- id
	}
}

// Apply changes only what differs from the last model.
func (b *systrayBackend) Apply(m tray.Model) {
	if m.Icon != b.last.Icon {
		systray.SetIcon(iconBytes(m.Icon))
	}
	if m.Tooltip != b.last.Tooltip {
		systray.SetTooltip(m.Tooltip)
	}
	for id, want := range m.Items {
		have, it := b.last.Items[id], b.items[id]
		if want.Title != have.Title {
			it.SetTitle(escapeTitle(runtime.GOOS, want.Title))
		}
		if want.Enabled != have.Enabled {
			if want.Enabled {
				it.Enable()
			} else {
				it.Disable()
			}
		}
		if want.Visible != have.Visible {
			if want.Visible {
				it.Show()
			} else {
				it.Hide()
			}
		}
		if want.Checked != have.Checked {
			if want.Checked {
				it.Check()
			} else {
				it.Uncheck()
			}
		}
	}
	b.last = m
}

func (b *systrayBackend) Clicks() <-chan tray.ItemID { return b.clicks }

func (b *systrayBackend) Quit() { systray.Quit() }
