// Package icons holds bwf-tray's four icons (contracts §26.11): the SVG
// sources, and the PNG (Linux, macOS) and ICO (Windows) files generated
// from them by gen.go and committed. It imports only the standard
// library, so that internal/tray and cmd/bwf-tray both use State.
package icons

//go:generate go run gen.go

import _ "embed"

// State is what the icon says.
type State int

const (
	OK      State = iota // the last backup worked, nothing to do
	Busy                 // a backup (or another operation) is running
	Warning              // something needs a look: warnings, alerts, paused
	Error                // backups do not work or bwfd does not answer
)

// String names the state as its files do.
func (s State) String() string {
	switch s {
	case OK:
		return "ok"
	case Busy:
		return "busy"
	case Warning:
		return "warning"
	case Error:
		return "error"
	}
	return "unknown"
}

// States lists every state, in order.
var States = []State{OK, Busy, Warning, Error}

var (
	//go:embed ok.png
	okPNG []byte
	//go:embed busy.png
	busyPNG []byte
	//go:embed warning.png
	warningPNG []byte
	//go:embed error.png
	errorPNG []byte
	//go:embed ok.ico
	okICO []byte
	//go:embed busy.ico
	busyICO []byte
	//go:embed warning.ico
	warningICO []byte
	//go:embed error.ico
	errorICO []byte
)

// PNG is the 64×64 icon of s (the error icon for an unknown state).
func PNG(s State) []byte {
	switch s {
	case OK:
		return okPNG
	case Busy:
		return busyPNG
	case Warning:
		return warningPNG
	}
	return errorPNG
}

// ICO is the Windows icon of s, frames of 16, 24, 32 and 48 pixels.
func ICO(s State) []byte {
	switch s {
	case OK:
		return okICO
	case Busy:
		return busyICO
	case Warning:
		return warningICO
	}
	return errorICO
}
