package main

import "github.com/backupwithfriends/bwf/internal/tray"

// menuLayer is the part of the tray library that building the menu
// uses: the systray backend in systray.go, a fake in tests.
type menuLayer interface {
	AddSeparator()
	AddItem(id tray.ItemID, checkbox bool)
}

// buildMenu adds every item in the order of tray.ItemID, with a separator
// before the items SeparatorBefore names (contracts §28.0.1).
func buildMenu(l menuLayer) {
	for id := tray.ItemID(0); id < tray.NumItems; id++ {
		if id.SeparatorBefore() {
			l.AddSeparator()
		}
		l.AddItem(id, id.IsCheckbox())
	}
}
